package management

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/agentlogin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

const (
	// agyProvider names the openai-compatibility provider that serves the host's agy.
	agyProvider = "agy"
	// agyBridgeKey is sent to the loopback-only bridge, which does not check it.
	agyBridgeKey = "local-agy-bridge"
)

// agyEfforts is agy's effort ladder, lowest first; `agy models` lists one id per effort
// (gemini-4-hydrogen-high).
var agyEfforts = []string{"low", "medium", "high", "xhigh", "max"}

type agyModelView struct {
	ID       string `json:"id"`
	Upstream string `json:"upstream"`
	Name     string `json:"name,omitempty"`
}

// GetAgyModels lists the agy models the hub currently serves.
func (h *Handler) GetAgyModels(c *gin.Context) {
	h.mu.Lock()
	defer h.mu.Unlock()
	entry := findAgyProvider(h.cfg)
	c.JSON(http.StatusOK, gin.H{"configured": entry != nil, "models": agyModelViews(entry)})
}

// SyncAgyModels asks the host's agy which models its account can use and serves exactly
// those as agy/<model>, adding the agy provider to the config if it is missing. Run it after
// signing agy in and after a plan change (new models such as Gemini 4 Neon or Carbon appear
// only when the account's plan includes them).
func (h *Handler) SyncAgyModels(c *gin.Context) {
	socket := filepath.Join(filepath.Dir(h.configFilePath), agentlogin.SocketName)
	if _, errStat := os.Stat(socket); errStat != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "the agent helper is not running on the host (systemctl --user start cliproxy-agent-login)"})
		return
	}
	listed, errList := fetchAgyModels(c.Request.Context(), socket)
	if errList != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": errList.Error()})
		return
	}
	models := agyConfigModels(listed)
	if len(models) == 0 {
		c.JSON(http.StatusBadGateway, gin.H{"error": "agy lists no models for this account"})
		return
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	index := -1
	for i := range h.cfg.OpenAICompatibility {
		if strings.EqualFold(strings.TrimSpace(h.cfg.OpenAICompatibility[i].Name), agyProvider) {
			index = i
			break
		}
	}
	var previous []config.OpenAICompatibilityModel
	if index < 0 {
		port := h.cfg.Port
		if port == 0 {
			port = 8317
		}
		retry := 0
		h.cfg.OpenAICompatibility = append(h.cfg.OpenAICompatibility, config.OpenAICompatibility{
			Name:          agyProvider,
			BaseURL:       fmt.Sprintf("http://127.0.0.1:%d/agent-bridge/v1", port),
			RequestRetry:  &retry,
			APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: agyBridgeKey, ProxyURL: "direct"}},
		})
		index = len(h.cfg.OpenAICompatibility) - 1
	} else {
		previous = h.cfg.OpenAICompatibility[index].Models
	}
	added, removed := diffModelAliases(previous, models)
	entry := &h.cfg.OpenAICompatibility[index]
	if reflect.DeepEqual(previous, models) {
		c.JSON(http.StatusOK, gin.H{"configured": true, "models": agyModelViews(entry), "added": 0, "removed": 0})
		return
	}
	entry.Models = models
	h.persistLockedWithResponse(c, http.StatusOK, gin.H{"configured": true, "models": agyModelViews(entry), "added": added, "removed": removed})
}

type listedAgyModel struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func fetchAgyModels(ctx context.Context, socket string) ([]listedAgyModel, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	req, errReq := http.NewRequestWithContext(ctx, http.MethodGet, "http://agent-login/v1/models?refresh=1", nil)
	if errReq != nil {
		return nil, errReq
	}
	resp, errDo := agentlogin.Client(socket).Do(req)
	if errDo != nil {
		return nil, fmt.Errorf("agent helper: %w", errDo)
	}
	defer func() { _ = resp.Body.Close() }()
	var body struct {
		Data  []listedAgyModel `json:"data"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if errDecode := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 1<<20)).Decode(&body); errDecode != nil {
		return nil, fmt.Errorf("agent helper: unreadable model list (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		if body.Error != nil && body.Error.Message != "" {
			return nil, fmt.Errorf("%s", body.Error.Message)
		}
		return nil, fmt.Errorf("agent helper: HTTP %d", resp.StatusCode)
	}
	return body.Data, nil
}

// agyConfigModels serves one model per Gemini family (gemini-4-hydrogen for
// gemini-4-hydrogen-low ... -xhigh) with the efforts agy offers as its reasoning levels, so a
// client picks the model once and its reasoning level becomes agy's --effort. Claude models
// agy offers are left out: their names would collide with the hub's own Claude models.
func agyConfigModels(listed []listedAgyModel) []config.OpenAICompatibilityModel {
	models := make([]config.OpenAICompatibilityModel, 0, 4)
	index := make(map[string]int, 4)
	for _, model := range listed {
		id := strings.TrimSpace(model.ID)
		if !strings.HasPrefix(id, "gemini-") {
			continue
		}
		for _, effort := range agyEfforts {
			family, ok := strings.CutSuffix(id, "-"+effort)
			if !ok {
				continue
			}
			i, seen := index[family]
			if !seen {
				name, _, _ := strings.Cut(strings.TrimSpace(model.Name), " (")
				i = len(models)
				index[family] = i
				models = append(models, config.OpenAICompatibilityModel{Name: family, Alias: family, DisplayName: name, Thinking: &registry.ThinkingSupport{}})
			}
			models[i].Thinking.Levels = append(models[i].Thinking.Levels, effort)
			break
		}
	}
	for _, model := range models {
		slices.SortFunc(model.Thinking.Levels, func(a, b string) int {
			return slices.Index(agyEfforts, a) - slices.Index(agyEfforts, b)
		})
	}
	return models
}

func diffModelAliases(previous, next []config.OpenAICompatibilityModel) (added, removed int) {
	before := make(map[string]string, len(previous))
	for _, model := range previous {
		before[model.Alias] = model.Name
	}
	after := make(map[string]string, len(next))
	for _, model := range next {
		after[model.Alias] = model.Name
		if upstream, ok := before[model.Alias]; !ok || upstream != model.Name {
			added++
		}
	}
	for alias := range before {
		if _, ok := after[alias]; !ok {
			removed++
		}
	}
	return added, removed
}

func findAgyProvider(cfg *config.Config) *config.OpenAICompatibility {
	if cfg == nil {
		return nil
	}
	for i := range cfg.OpenAICompatibility {
		if strings.EqualFold(strings.TrimSpace(cfg.OpenAICompatibility[i].Name), agyProvider) {
			return &cfg.OpenAICompatibility[i]
		}
	}
	return nil
}

func agyModelViews(entry *config.OpenAICompatibility) []agyModelView {
	views := []agyModelView{}
	if entry == nil {
		return views
	}
	prefix := strings.Trim(strings.TrimSpace(entry.Prefix), "/")
	for _, model := range entry.Models {
		id := model.Alias
		if id == "" {
			id = model.Name
		}
		if prefix != "" {
			id = prefix + "/" + id
		}
		views = append(views, agyModelView{ID: id, Upstream: model.Name, Name: model.DisplayName})
	}
	return views
}
