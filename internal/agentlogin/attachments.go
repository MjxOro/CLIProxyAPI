package agentlogin

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const (
	// maxTurnRequestBytes bounds JSON bodies sent to POST /agy/sessions and POST /agy/sessions/{id}/turns.
	maxTurnRequestBytes = 64 << 20 // 64 MiB
	// maxTurnAttachments caps the number of inline media/file attachments accepted per turn.
	maxTurnAttachments = 20
	// maxSingleAttachmentBytes bounds one decoded attachment.
	maxSingleAttachmentBytes = 25 << 20 // 25 MiB
	// maxTurnAttachmentsTotalBytes bounds the total decoded size of all attachments in one turn.
	maxTurnAttachmentsTotalBytes = 48 << 20 // 48 MiB
)

// TurnAttachment carries an inline media or file attachment for an agy turn.
type TurnAttachment struct {
	ID         string `json:"id,omitempty"`
	Filename   string `json:"filename,omitempty"`
	MediaType  string `json:"media_type,omitempty"`
	DataBase64 string `json:"data_base64"`
}

// TurnAttachmentSummary stores lightweight metadata in TurnRecord (never raw bytes).
type TurnAttachmentSummary struct {
	Filename  string `json:"filename"`
	MediaType string `json:"media_type,omitempty"`
	SizeBytes int    `json:"size_bytes"`
}

// AttachmentPlaceholder returns the inline marker replaced with the staged local file path.
func AttachmentPlaceholder(id string) string {
	return "<<AGY_ATTACHMENT:" + id + ">>"
}

// AttachmentDigest returns the lowercase SHA-256 hex digest of raw attachment bytes.
func AttachmentDigest(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// TurnAttachmentDigest decodes att.DataBase64 using attachment validation rules and returns
// the lowercase SHA-256 hex digest of the decoded bytes.
func TurnAttachmentDigest(att TurnAttachment) (string, error) {
	decoded, errDecode := decodeBase64Attachment(att.DataBase64)
	if errDecode != nil {
		return "", errDecode
	}
	return AttachmentDigest(decoded), nil
}

type validatedAttachment struct {
	id        string
	filename  string
	mediaType string
	data      []byte
}

type stagedAttachment struct {
	id        string
	path      string
	filename  string
	mediaType string
	sizeBytes int
	digest    string
}

type stagedTurnAttachments struct {
	sessionDir string
	files      []stagedAttachment
	cleanup    func()
}

func (s *stagedTurnAttachments) digests() []string {
	if s == nil || len(s.files) == 0 {
		return nil
	}
	out := make([]string, 0, len(s.files))
	for _, f := range s.files {
		if f.digest != "" {
			out = append(out, f.digest)
		}
	}
	return out
}

var errTurnRequestTooLarge = errors.New("request body exceeds 64 MiB limit")

func decodeJSONBody(w http.ResponseWriter, r *http.Request, limit int64, dst any, allowEOF bool) (int, error) {
	reader := http.MaxBytesReader(w, r.Body, limit)
	errDecode := json.NewDecoder(reader).Decode(dst)
	if errDecode == nil {
		return 0, nil
	}
	if allowEOF && errors.Is(errDecode, io.EOF) {
		return 0, nil
	}
	var maxBytesErr *http.MaxBytesError
	if errors.As(errDecode, &maxBytesErr) {
		return http.StatusRequestEntityTooLarge, errTurnRequestTooLarge
	}
	return http.StatusBadRequest, errors.New("invalid request body")
}

func validateTurnAttachments(raw []TurnAttachment) ([]validatedAttachment, int, error) {
	if len(raw) == 0 {
		return nil, 0, nil
	}
	if len(raw) > maxTurnAttachments {
		return nil, http.StatusBadRequest, fmt.Errorf("too many attachments (%d > %d)", len(raw), maxTurnAttachments)
	}
	out := make([]validatedAttachment, 0, len(raw))
	totalBytes := 0
	for i, item := range raw {
		decoded, errDecode := decodeBase64Attachment(item.DataBase64)
		if errDecode != nil {
			return nil, http.StatusBadRequest, fmt.Errorf("attachment %d: %w", i+1, errDecode)
		}
		if len(decoded) == 0 {
			return nil, http.StatusBadRequest, fmt.Errorf("attachment %d is empty", i+1)
		}
		if len(decoded) > maxSingleAttachmentBytes {
			return nil, http.StatusRequestEntityTooLarge, fmt.Errorf("attachment %d exceeds %d MiB limit", i+1, maxSingleAttachmentBytes>>20)
		}
		totalBytes += len(decoded)
		if totalBytes > maxTurnAttachmentsTotalBytes {
			return nil, http.StatusRequestEntityTooLarge, fmt.Errorf("total attachments exceed %d MiB limit", maxTurnAttachmentsTotalBytes>>20)
		}
		mediaType := normalizeMediaType(item.MediaType, item.Filename, decoded)
		filename := sanitizeAttachmentFilename(item.Filename, mediaType, i+1)
		out = append(out, validatedAttachment{
			id:        strings.TrimSpace(item.ID),
			filename:  filename,
			mediaType: mediaType,
			data:      decoded,
		})
	}
	return out, 0, nil
}

func decodeBase64Attachment(raw string) ([]byte, error) {
	cleaned := strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\t', '\r', '\n':
			return -1
		default:
			return r
		}
	}, raw)
	if cleaned == "" {
		return nil, errors.New("missing data_base64")
	}
	if decoded, errStd := base64.StdEncoding.DecodeString(cleaned); errStd == nil {
		return decoded, nil
	}
	if decoded, errRaw := base64.RawStdEncoding.DecodeString(cleaned); errRaw == nil {
		return decoded, nil
	}
	if decoded, errURL := base64.URLEncoding.DecodeString(cleaned); errURL == nil {
		return decoded, nil
	}
	if decoded, errRawURL := base64.RawURLEncoding.DecodeString(cleaned); errRawURL == nil {
		return decoded, nil
	}
	return nil, errors.New("invalid base64 data")
}

func normalizeMediaType(declared, filename string, data []byte) string {
	mt := strings.ToLower(strings.TrimSpace(declared))
	if idx := strings.IndexByte(mt, ';'); idx >= 0 {
		mt = strings.TrimSpace(mt[:idx])
	}
	switch mt {
	case "image/jpg":
		mt = "image/jpeg"
	case "audio/mp3":
		mt = "audio/mpeg"
	case "audio/x-wav", "audio/wave":
		mt = "audio/wav"
	case "audio/x-m4a", "audio/m4a":
		mt = "audio/mp4"
	}
	if mt != "" && mt != "application/octet-stream" {
		return mt
	}
	if sniffed := detectMediaTypeFromBytes(data); sniffed != "" {
		return sniffed
	}
	if ext := strings.ToLower(filepath.Ext(strings.TrimSpace(filename))); ext != "" {
		if byExt := mediaTypeFromExtension(ext); byExt != "" {
			return byExt
		}
	}
	if mt != "" {
		return mt
	}
	return "application/octet-stream"
}

func detectMediaTypeFromBytes(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	if len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
		return "image/png"
	}
	if len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff {
		return "image/jpeg"
	}
	if len(data) >= 6 && (bytes.HasPrefix(data, []byte("GIF87a")) || bytes.HasPrefix(data, []byte("GIF89a"))) {
		return "image/gif"
	}
	if len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) {
		if bytes.Equal(data[8:12], []byte("WEBP")) {
			return "image/webp"
		}
		if bytes.Equal(data[8:12], []byte("WAVE")) {
			return "audio/wav"
		}
		if bytes.Equal(data[8:12], []byte("AVI ")) {
			return "video/x-msvideo"
		}
	}
	if len(data) >= 5 && bytes.HasPrefix(data, []byte("%PDF-")) {
		return "application/pdf"
	}
	if len(data) >= 4 && bytes.Equal(data[:4], []byte("OggS")) {
		return "audio/ogg"
	}
	if len(data) >= 4 && bytes.Equal(data[:4], []byte("fLaC")) {
		return "audio/flac"
	}
	if len(data) >= 3 && bytes.Equal(data[:3], []byte("ID3")) {
		return "audio/mpeg"
	}
	if len(data) >= 12 && bytes.Equal(data[4:8], []byte("ftyp")) {
		brand := strings.ToLower(string(data[8:12]))
		switch {
		case brand == "heic" || brand == "heix" || brand == "hevc" || brand == "mif1":
			return "image/heic"
		case brand == "avif" || brand == "avis":
			return "image/avif"
		case brand == "m4a ":
			return "audio/mp4"
		case brand == "qt  ":
			return "video/quicktime"
		default:
			return "video/mp4"
		}
	}
	if len(data) >= 4 && bytes.Equal(data[:4], []byte{0x1a, 0x45, 0xdf, 0xa3}) {
		return "video/webm"
	}
	if len(data) >= 2 && bytes.Equal(data[:2], []byte("BM")) {
		return "image/bmp"
	}
	if len(data) >= 4 && (bytes.Equal(data[:4], []byte{'I', 'I', '*', 0}) || bytes.Equal(data[:4], []byte{'M', 'M', 0, '*'})) {
		return "image/tiff"
	}
	trimmed := bytes.TrimSpace(data[:min(len(data), 512)])
	if bytes.HasPrefix(trimmed, []byte("<svg")) || (bytes.HasPrefix(trimmed, []byte("<?xml")) && bytes.Contains(trimmed, []byte("<svg"))) {
		return "image/svg+xml"
	}
	detected := http.DetectContentType(data)
	if idx := strings.IndexByte(detected, ';'); idx >= 0 {
		detected = strings.TrimSpace(detected[:idx])
	}
	if detected != "" && detected != "application/octet-stream" {
		return detected
	}
	return ""
}

func mediaTypeFromExtension(ext string) string {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".bmp":
		return "image/bmp"
	case ".tif", ".tiff":
		return "image/tiff"
	case ".svg":
		return "image/svg+xml"
	case ".heic":
		return "image/heic"
	case ".heif":
		return "image/heif"
	case ".avif":
		return "image/avif"
	case ".pdf":
		return "application/pdf"
	case ".mp3":
		return "audio/mpeg"
	case ".wav":
		return "audio/wav"
	case ".ogg":
		return "audio/ogg"
	case ".opus":
		return "audio/opus"
	case ".flac":
		return "audio/flac"
	case ".aac":
		return "audio/aac"
	case ".m4a":
		return "audio/mp4"
	case ".mp4":
		return "video/mp4"
	case ".mov":
		return "video/quicktime"
	case ".webm":
		return "video/webm"
	case ".avi":
		return "video/x-msvideo"
	case ".mkv":
		return "video/x-matroska"
	case ".txt":
		return "text/plain"
	case ".md":
		return "text/markdown"
	case ".csv":
		return "text/csv"
	case ".json":
		return "application/json"
	default:
		if mt := mime.TypeByExtension(ext); mt != "" {
			if idx := strings.IndexByte(mt, ';'); idx >= 0 {
				mt = strings.TrimSpace(mt[:idx])
			}
			return strings.ToLower(mt)
		}
		return ""
	}
}

func extensionFromMediaType(mediaType string) string {
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "image/jpeg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "image/bmp":
		return ".bmp"
	case "image/tiff":
		return ".tiff"
	case "image/svg+xml":
		return ".svg"
	case "image/heic":
		return ".heic"
	case "image/heif":
		return ".heif"
	case "image/avif":
		return ".avif"
	case "application/pdf":
		return ".pdf"
	case "audio/mpeg":
		return ".mp3"
	case "audio/wav":
		return ".wav"
	case "audio/ogg":
		return ".ogg"
	case "audio/opus":
		return ".opus"
	case "audio/flac":
		return ".flac"
	case "audio/aac":
		return ".aac"
	case "audio/mp4":
		return ".m4a"
	case "audio/webm":
		return ".webm"
	case "video/mp4":
		return ".mp4"
	case "video/quicktime":
		return ".mov"
	case "video/webm":
		return ".webm"
	case "video/x-msvideo":
		return ".avi"
	case "video/x-matroska":
		return ".mkv"
	case "text/plain":
		return ".txt"
	case "text/markdown":
		return ".md"
	case "text/csv":
		return ".csv"
	case "text/html":
		return ".html"
	case "application/json":
		return ".json"
	default:
		if exts, errExt := mime.ExtensionsByType(mediaType); errExt == nil && len(exts) > 0 {
			return exts[0]
		}
		return ".bin"
	}
}

func mediaCategoryLabel(mediaType string) string {
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	switch {
	case strings.HasPrefix(mt, "image/"):
		return "image"
	case strings.HasPrefix(mt, "audio/"):
		return "audio"
	case strings.HasPrefix(mt, "video/"):
		return "video"
	case mt == "application/pdf":
		return "document"
	default:
		return "file"
	}
}

func sanitizeAttachmentFilename(rawName, mediaType string, index int) string {
	base := strings.TrimSpace(rawName)
	if base != "" {
		base = strings.ReplaceAll(base, `\`, "/")
		base = filepath.Base(base)
	}
	ext := strings.ToLower(filepath.Ext(base))
	stem := strings.TrimSuffix(base, filepath.Ext(base))

	var sb strings.Builder
	for _, r := range stem {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			sb.WriteRune(r)
		case r == '.':
			if sb.Len() > 0 {
				sb.WriteRune('.')
			}
		default:
			if sb.Len() > 0 {
				sb.WriteRune('_')
			}
		}
		if sb.Len() >= 64 {
			break
		}
	}
	cleanStem := strings.Trim(sb.String(), "._-")
	if cleanStem == "" {
		cleanStem = mediaCategoryLabel(mediaType)
	}

	var cleanExt string
	if ext != "" && len(ext) <= 10 {
		validExt := true
		for _, r := range ext[1:] {
			if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')) {
				validExt = false
				break
			}
		}
		if validExt {
			cleanExt = ext
		}
	}
	inferredExt := extensionFromMediaType(mediaType)
	if cleanExt == "" || (cleanExt == ".bin" && inferredExt != ".bin") {
		cleanExt = inferredExt
	}
	return fmt.Sprintf("%02d_%s%s", index, cleanStem, cleanExt)
}

func sessionAttachmentsDir(stateDir, sessionID string) string {
	if strings.TrimSpace(stateDir) == "" || strings.TrimSpace(sessionID) == "" {
		return ""
	}
	return filepath.Join(stateDir, "attachments", sessionID)
}

func (st *sessionStore) removeSessionAttachments(ids []string) {
	if st == nil || strings.TrimSpace(st.cfg.StateDir) == "" {
		return
	}
	prefix := filepath.Join(st.cfg.StateDir, "attachments") + string(filepath.Separator)
	for _, id := range ids {
		dir := sessionAttachmentsDir(st.cfg.StateDir, id)
		if dir != "" && strings.HasPrefix(filepath.Clean(dir), prefix) {
			removeDir(dir)
		}
	}
}

func (s *Service) stageTurnAttachments(sessionID string, turnIndex int, items []validatedAttachment) (*stagedTurnAttachments, error) {
	if len(items) == 0 {
		// If previous turns staged attachments for this session, keep passing --add-dir
		// so agy can still inspect earlier media in the conversation.
		existingDir := sessionAttachmentsDir(s.cfg.StateDir, sessionID)
		if existingDir != "" {
			if info, errStat := os.Stat(existingDir); errStat == nil && info.IsDir() {
				return &stagedTurnAttachments{sessionDir: existingDir, cleanup: func() {}}, nil
			}
		}
		return &stagedTurnAttachments{cleanup: func() {}}, nil
	}

	var sessionDir, turnDir string
	cleanup := func() {}
	if strings.TrimSpace(s.cfg.StateDir) != "" {
		sessionDir = sessionAttachmentsDir(s.cfg.StateDir, sessionID)
		turnDir = filepath.Join(sessionDir, fmt.Sprintf("turn-%03d", turnIndex))
		if errMkdir := os.MkdirAll(turnDir, 0o700); errMkdir != nil {
			return nil, fmt.Errorf("create attachments dir: %w", errMkdir)
		}
	} else {
		tmpDir, errTmp := os.MkdirTemp("", "agy-attachments-*")
		if errTmp != nil {
			return nil, fmt.Errorf("create temp attachments dir: %w", errTmp)
		}
		sessionDir = tmpDir
		turnDir = tmpDir
		cleanup = func() { _ = os.RemoveAll(tmpDir) }
	}

	resolvedTurnDir, errEval := filepath.EvalSymlinks(turnDir)
	if errEval != nil {
		resolvedTurnDir = filepath.Clean(turnDir)
	}
	files := make([]stagedAttachment, 0, len(items))
	for _, item := range items {
		dest := filepath.Join(resolvedTurnDir, item.filename)
		if !strings.HasPrefix(dest, resolvedTurnDir+string(filepath.Separator)) {
			cleanup()
			return nil, fmt.Errorf("attachment filename %q escapes turn directory", item.filename)
		}
		if errWrite := os.WriteFile(dest, item.data, 0o600); errWrite != nil {
			cleanup()
			return nil, fmt.Errorf("write attachment %s: %w", item.filename, errWrite)
		}
		files = append(files, stagedAttachment{
			id:        item.id,
			path:      dest,
			filename:  item.filename,
			mediaType: item.mediaType,
			sizeBytes: len(item.data),
			digest:    AttachmentDigest(item.data),
		})
	}
	return &stagedTurnAttachments{
		sessionDir: sessionDir,
		files:      files,
		cleanup:    cleanup,
	}, nil
}

func formatAttachmentSize(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/float64(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", (n+512)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func applyStagedAttachmentsToPrompt(prompt string, files []stagedAttachment) string {
	if len(files) == 0 {
		return prompt
	}
	rewritten := prompt
	for _, f := range files {
		if f.id == "" {
			continue
		}
		marker := AttachmentPlaceholder(f.id)
		label := fmt.Sprintf("[Attached %s (%s, %s): %s]", mediaCategoryLabel(f.mediaType), f.mediaType, formatAttachmentSize(f.sizeBytes), f.path)
		rewritten = strings.ReplaceAll(rewritten, marker, label)
	}

	var block strings.Builder
	block.WriteString("<attached-media>\n")
	block.WriteString("The user attached the following local media/file(s) to this message. Call `read_file` on each relevant path to inspect them before answering:\n")
	for _, f := range files {
		fmt.Fprintf(&block, "- %s (%s, %s)\n", f.path, f.mediaType, formatAttachmentSize(f.sizeBytes))
	}
	block.WriteString("</attached-media>")

	trimmed := strings.TrimSpace(rewritten)
	if trimmed == "" {
		return "The user sent the attached media/file(s) below without additional text. Inspect them using `read_file` and respond helpfully.\n\n" + block.String()
	}
	return trimmed + "\n\n" + block.String()
}

func summarizeStagedAttachments(files []stagedAttachment) []TurnAttachmentSummary {
	if len(files) == 0 {
		return nil
	}
	out := make([]TurnAttachmentSummary, 0, len(files))
	for _, f := range files {
		out = append(out, TurnAttachmentSummary{
			Filename:  f.filename,
			MediaType: f.mediaType,
			SizeBytes: f.sizeBytes,
		})
	}
	return out
}
