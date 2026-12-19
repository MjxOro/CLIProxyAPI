package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	log "github.com/sirupsen/logrus"
)

const (
	stencilSpotlightDefaultOrigin = "https://cloud.stencil.so"
	stencilSpotlightMaxBytes      = 32 << 20
	stencilSpotlightDefaultClient = "omp"
)

// registerStencilRoutes exposes the Stencil Cloud Spotlight proxy behind hub API-key auth.
// A Stencil key stored on the hub is the upstream bearer; the caller only needs its hub key.
func (s *Server) registerStencilRoutes(v1 *gin.RouterGroup) {
	v1.GET("/spotlight", s.stencilSpotlight)
	v1.POST("/spotlight", s.stencilSpotlight)
}

func (s *Server) stencilSpotlight(c *gin.Context) {
	cfg := s.getConfig()
	origin, key := stencilCloudFromConfig(cfg)
	if key == "" {
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error":   "service_unavailable",
			"message": "no OMP Pass key is configured on the hub",
		})
		return
	}
	if c.Request.Method == http.MethodPost {
		encoding := strings.TrimSpace(c.GetHeader("Content-Encoding"))
		if encoding != "" && !strings.EqualFold(encoding, "identity") && !strings.EqualFold(encoding, "gzip") && !strings.EqualFold(encoding, "zstd") {
			c.JSON(http.StatusUnsupportedMediaType, gin.H{
				"error":   "unsupported_content_encoding",
				"message": "Spotlight accepts identity, gzip or zstd",
			})
			return
		}
	}

	var body io.Reader
	if c.Request.Method == http.MethodPost {
		payload, errRead := io.ReadAll(io.LimitReader(c.Request.Body, stencilSpotlightMaxBytes+1))
		if errRead != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request_error", "message": "could not read request body"})
			return
		}
		if len(payload) > stencilSpotlightMaxBytes {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "payload_too_large", "message": "Spotlight request exceeds 32 MiB"})
			return
		}
		body = bytes.NewReader(payload)
	}

	target := strings.TrimRight(origin, "/") + "/v1/spotlight"
	upstreamReq, errReq := http.NewRequestWithContext(c.Request.Context(), c.Request.Method, target, body)
	if errReq != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "server_error", "message": "could not build Spotlight request"})
		return
	}
	upstreamReq.Header.Set("Authorization", "Bearer "+key)
	upstreamReq.Header.Set("User-Agent", stencilSpotlightUserAgent(c.Request.Header))
	clientHeader := strings.TrimSpace(c.GetHeader("X-Stencil-Client"))
	if clientHeader == "" {
		clientHeader = stencilSpotlightDefaultClient
	}
	upstreamReq.Header.Set("X-Stencil-Client", clientHeader)
	if sessionID := strings.TrimSpace(c.GetHeader("X-Session-ID")); sessionID != "" {
		upstreamReq.Header.Set("X-Session-ID", sessionID)
	}
	if speed := strings.TrimSpace(c.GetHeader("X-Stencil-Speed")); speed != "" {
		upstreamReq.Header.Set("X-Stencil-Speed", speed)
	}
	if c.Request.Method == http.MethodPost {
		upstreamReq.Header.Set("Content-Type", "application/json")
		if encoding := strings.TrimSpace(c.GetHeader("Content-Encoding")); encoding != "" {
			upstreamReq.Header.Set("Content-Encoding", encoding)
		}
	}
	upstreamReq.Header.Set("Accept", "application/json")

	client := &http.Client{}
	resp, errDo := client.Do(upstreamReq)
	if errDo != nil {
		if errors.Is(errDo, context.Canceled) {
			c.AbortWithStatus(http.StatusRequestTimeout)
			return
		}
		log.Warnf("stencil spotlight: upstream request failed: %v", errDo)
		c.JSON(http.StatusBadGateway, gin.H{"error": "bad_gateway", "message": "Stencil Cloud is unreachable"})
		return
	}
	defer func() {
		if errClose := resp.Body.Close(); errClose != nil {
			log.Debugf("stencil spotlight: close response body: %v", errClose)
		}
	}()

	for _, name := range []string{
		"Content-Type",
		"Stencil-Cost-Usd",
		"X-Request-Id",
		"Retry-After",
		"Retry-After-Ms",
		"X-Ratelimit-Reset",
		"X-Ratelimit-Reset-Ms",
	} {
		if value := resp.Header.Get(name); value != "" {
			c.Header(name, value)
		}
	}
	c.Header("Cache-Control", "no-store")
	c.Status(resp.StatusCode)
	if _, errCopy := io.Copy(c.Writer, resp.Body); errCopy != nil {
		log.Debugf("stencil spotlight: copy response body: %v", errCopy)
	}
}

func stencilSpotlightUserAgent(headers http.Header) string {
	if ua := strings.TrimSpace(headers.Get("User-Agent")); ua != "" {
		return ua
	}
	return stencilSpotlightDefaultClient
}

func stencilCloudFromConfig(cfg *config.Config) (origin, key string) {
	origin = stencilSpotlightDefaultOrigin
	if cfg == nil {
		return origin, ""
	}
	for i := range cfg.OpenAICompatibility {
		compat := &cfg.OpenAICompatibility[i]
		if compat.Disabled {
			continue
		}
		name := strings.ToLower(strings.TrimSpace(compat.Name))
		base := strings.ToLower(strings.TrimSpace(compat.BaseURL))
		if name != "stencil" && !strings.Contains(base, "stencil.so") {
			continue
		}
		if u := strings.TrimSpace(compat.BaseURL); u != "" {
			origin = strings.TrimRight(strings.TrimSuffix(strings.TrimRight(u, "/"), "/v1"), "/")
		}
		for _, entry := range compat.APIKeyEntries {
			if k := strings.TrimSpace(entry.APIKey); k != "" {
				return origin, k
			}
		}
	}
	return origin, ""
}
