package management

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/agentlogin"
)

// agyQuotaWindow is a dashboard limit bar built from one agy quota bucket.
type agyQuotaWindow struct {
	Name        string     `json:"name"`
	Label       string     `json:"label"`
	Weekly      bool       `json:"weekly"`
	UsedPercent *float64   `json:"used_percent,omitempty"`
	ResetsAt    *time.Time `json:"resets_at,omitempty"`
	Exhausted   bool       `json:"exhausted"`
}

// agyQuotaView is what the dashboard shows for the agy account.
type agyQuotaView struct {
	Windows  []agyQuotaWindow
	PlanTier string
	Email    string
	ReadAt   time.Time
	Error    string
}

// fetchAgyQuota reads the helper's cached agy quota without waiting for a new reading.
func (h *Handler) fetchAgyQuota(ctx context.Context) agyQuotaView {
	socket := filepath.Join(filepath.Dir(h.configFilePath), agentlogin.SocketName)
	if _, errStat := os.Stat(socket); errStat != nil {
		return agyQuotaView{Error: "the agent helper is not running on the host"}
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, errReq := http.NewRequestWithContext(ctx, http.MethodGet, "http://agent-login/agy/quota", nil)
	if errReq != nil {
		return agyQuotaView{Error: errReq.Error()}
	}
	resp, errDo := agentlogin.Client(socket).Do(req)
	if errDo != nil {
		return agyQuotaView{Error: "agent helper: " + errDo.Error()}
	}
	defer func() { _ = resp.Body.Close() }()
	var state agentlogin.QuotaState
	if errDecode := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 1<<20)).Decode(&state); errDecode != nil {
		return agyQuotaView{Error: "agent helper: unreadable quota"}
	}
	view := agyQuotaView{Error: state.Error}
	if state.Quota != nil {
		view.Windows = agyQuotaWindows(state.Quota.Buckets)
		view.PlanTier, view.Email, view.ReadAt = state.Quota.PlanTier, state.Quota.Email, state.Quota.ReadAt
	}
	return view
}

// agyQuotaWindows turns agy's quota buckets (gemini-5h, gemini-weekly, 3p-5h, 3p-weekly, ...)
// into limit bars: Gemini first, short window before weekly. Disabled buckets (not on the
// plan) and amount-only buckets (credits) are left out.
func agyQuotaWindows(buckets map[string]agentlogin.QuotaBucket) []agyQuotaWindow {
	windows := make([]agyQuotaWindow, 0, len(buckets))
	for id, bucket := range buckets {
		if bucket.Disabled || bucket.RemainingFraction == nil {
			continue
		}
		remaining := min(max(*bucket.RemainingFraction, 0), 1)
		used := (1 - remaining) * 100
		window := agyQuotaWindow{Name: id, Label: agyBucketLabel(id), Weekly: strings.HasSuffix(id, "-weekly"), UsedPercent: &used, Exhausted: remaining <= 0}
		// agy reports an unset reset (the Unix epoch) for a bucket nothing has used yet.
		if resetsAt, errParse := time.Parse(time.RFC3339, bucket.ResetTime); errParse == nil && resetsAt.Year() > 2000 {
			window.ResetsAt = &resetsAt
		}
		windows = append(windows, window)
	}
	rank := func(w agyQuotaWindow) int {
		r := 0
		if !strings.HasPrefix(w.Name, "gemini") {
			r += 2
		}
		if w.Weekly {
			r++
		}
		return r
	}
	sort.Slice(windows, func(i, j int) bool {
		if rank(windows[i]) != rank(windows[j]) {
			return rank(windows[i]) < rank(windows[j])
		}
		return windows[i].Name < windows[j].Name
	})
	return windows
}

func agyBucketLabel(id string) string {
	family, period, _ := strings.Cut(id, "-")
	switch family {
	case "gemini":
		family = "Gemini"
	case "3p":
		family = "Claude & GPT"
	}
	switch period {
	case "5h":
		period = "5-hour"
	case "weekly":
		period = "weekly"
	case "":
		return family
	}
	return family + " " + period
}
