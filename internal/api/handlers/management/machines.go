package management

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/hubstats"
)

// machineNamePattern keeps machine names short, lowercase and safe inside a client key.
var machineNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,23}$`)

// CreateMachineKey issues a client key ("<name>-<32 hex>") for a new machine, adds it to
// access.api-keys and returns it once. Only its non-secret ID and hint are shown later.
func (h *Handler) CreateMachineKey(c *gin.Context) {
	var body struct {
		Name string `json:"name"`
	}
	if errBind := c.ShouldBindJSON(&body); errBind != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body"})
		return
	}
	name := strings.ToLower(strings.TrimSpace(body.Name))
	if !machineNamePattern.MatchString(name) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "name must be 1-24 lowercase letters, digits or dashes, starting with a letter or digit"})
		return
	}
	secret := make([]byte, 16)
	if _, errRand := rand.Read(secret); errRand != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to generate key"})
		return
	}
	key := name + "-" + hex.EncodeToString(secret)

	h.mu.Lock()
	defer h.mu.Unlock()
	for _, existing := range h.cfg.APIKeys {
		if machineKeyName(existing) == name {
			c.JSON(http.StatusConflict, gin.H{"error": "a machine with this name already exists; revoke it first"})
			return
		}
	}
	previous := h.cfg.APIKeys
	h.cfg.APIKeys = append(append([]string(nil), previous...), key)
	if !h.persistLockedWithResponse(c, http.StatusCreated, gin.H{
		"id":   hubstats.KeyID(key),
		"name": name,
		"hint": hubstats.KeyHint(key),
		"key":  key,
	}) {
		h.cfg.APIKeys = previous
	}
}

// DeleteMachineKey revokes the client key with the given ID. Requests using it are
// rejected as soon as the saved config is reloaded.
func (h *Handler) DeleteMachineKey(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	h.mu.Lock()
	defer h.mu.Unlock()
	kept := make([]string, 0, len(h.cfg.APIKeys))
	for _, key := range h.cfg.APIKeys {
		if hubstats.KeyID(key) != id {
			kept = append(kept, key)
		}
	}
	if len(kept) == len(h.cfg.APIKeys) {
		c.JSON(http.StatusNotFound, gin.H{"error": "machine not found"})
		return
	}
	if len(kept) == 0 {
		// With no client keys configured the proxy serves every request without a key.
		c.JSON(http.StatusConflict, gin.H{"error": "cannot revoke the last client key: the proxy would accept requests without a key; connect another machine first"})
		return
	}
	previous := h.cfg.APIKeys
	h.cfg.APIKeys = kept
	if !h.persistLocked(c) {
		h.cfg.APIKeys = previous
	}
}

// machineKeyName returns the name part of a key issued by CreateMachineKey, or "".
func machineKeyName(key string) string {
	dash := strings.LastIndexByte(key, '-')
	if dash <= 0 || len(key)-dash-1 != 32 {
		return ""
	}
	return key[:dash]
}

// hubMachines lists every configured client key with the activity seen for it, most
// recently seen first; keys that never connected come last.
func hubMachines(keys []string, seen []hubstats.Client) []hubstats.Client {
	byID := make(map[string]hubstats.Client, len(seen))
	for _, client := range seen {
		byID[client.ID] = client
	}
	machines := make([]hubstats.Client, 0, len(keys))
	for _, key := range keys {
		if strings.TrimSpace(key) == "" {
			continue
		}
		id := hubstats.KeyID(key)
		client, ok := byID[id]
		if !ok {
			client = hubstats.Client{ID: id, Key: hubstats.KeyHint(key)}
		}
		machines = append(machines, client)
	}
	sort.SliceStable(machines, func(i, j int) bool { return machines[i].LastSeen.After(machines[j].LastSeen) })
	return machines
}
