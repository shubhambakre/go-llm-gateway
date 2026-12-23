// Package proxy handles forwarding requests to upstream LLM providers.
package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/shubhambakre/go-llm-gateway/internal/cache"
	"github.com/shubhambakre/go-llm-gateway/internal/config"
	"github.com/shubhambakre/go-llm-gateway/internal/tracking"
)

// Proxy forwards OpenAI-compatible requests to a configured upstream model.
type Proxy struct {
	primary  config.ModelConfig
	fallback *config.ModelConfig
	tracker  *tracking.Tracker
	cache    *cache.Cache
	client   *http.Client
}

// New creates a Proxy with a default 30s upstream timeout and optional response cache.
func New(primary config.ModelConfig, fallback *config.ModelConfig, tracker *tracking.Tracker, respCache *cache.Cache) *Proxy {
	return NewWithTimeout(primary, fallback, tracker, respCache, 30*time.Second)
}

// NewWithTimeout creates a Proxy with an explicit per-attempt upstream timeout.
func NewWithTimeout(primary config.ModelConfig, fallback *config.ModelConfig, tracker *tracking.Tracker, respCache *cache.Cache, timeout time.Duration) *Proxy {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &Proxy{
		primary:  primary,
		fallback: fallback,
		tracker:  tracker,
		cache:    respCache,
		client: &http.Client{
			Timeout: timeout,
		},
	}
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// isStreamRequest checks if the request body requests server-sent events ("stream": true).
func isStreamRequest(body []byte) bool {
	var req struct {
		Stream bool `json:"stream"`
	}
	if err := json.Unmarshal(body, &req); err == nil {
		return req.Stream
	}
	return false
}

// ServeHTTP implements http.Handler — handles caching, streaming SSE, and single-hop failover.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "failed to read request body")
		return
	}

	stream := isStreamRequest(body)

	var cacheKey string
	if !stream && p.cache != nil {
		cacheKey = cache.Key(body)
		if entry, hit := p.cache.Get(cacheKey); hit {
			for k, vs := range entry.Header {
				if strings.EqualFold(k, "Content-Length") {
					continue
				}
				for _, v := range vs {
					w.Header().Add(k, v)
				}
			}
			w.Header().Set("X-Cache", "HIT")
			w.WriteHeader(entry.StatusCode)
			_, _ = w.Write(entry.Body)
			slog.Debug("cache hit", "key", cacheKey[:12])
			return
		}
	}

	primaryBody := rewriteModel(body, p.primary.Name)
	failoverUsed := false

	resp, upstreamName, err := p.forward(primaryBody, r, p.primary)
	if err != nil && p.fallback != nil {
		failoverUsed = true
		slog.Warn("primary model failed, trying fallback",
			"primary", p.primary.Name,
			"fallback", p.fallback.Name,
			"error", err,
		)
		fallbackBody := rewriteModel(body, p.fallback.Name)
		resp, upstreamName, err = p.forward(fallbackBody, r, *p.fallback)
	}
	if err != nil {
		slog.Error("all upstreams failed", "error", err)
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("upstream error: %s", err.Error()))
		return
	}
	defer resp.Body.Close()

	if stream {
		p.handleStream(w, resp, upstreamName, failoverUsed)
		return
	}
	p.handleUnary(w, resp, upstreamName, cacheKey, failoverUsed)
}

func (p *Proxy) handleStream(w http.ResponseWriter, resp *http.Response, upstreamName string, failoverUsed bool) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming unsupported by server")
		return
	}

	for k, vs := range resp.Header {
		if strings.EqualFold(k, "Content-Length") {
			continue
		}
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.Header().Set("X-Cache", "BYPASS")
	w.Header().Set("X-Gateway-Upstream", upstreamName)
	w.Header().Set("X-Gateway-Failover", fmt.Sprintf("%t", failoverUsed))
	w.WriteHeader(resp.StatusCode)
	flusher.Flush()

	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			_, _ = w.Write(buf[:n])
			flusher.Flush()
		}
		if err != nil {
			break
		}
	}
	p.tracker.Record(upstreamName, 0, 0, resp.StatusCode >= 400)
}

func (p *Proxy) handleUnary(w http.ResponseWriter, resp *http.Response, upstreamName, cacheKey string, failoverUsed bool) {
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, "failed to read upstream response")
		return
	}

	var usage struct {
		Usage *struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	isError := resp.StatusCode >= 400
	if json.Unmarshal(respBody, &usage) == nil && usage.Usage != nil {
		p.tracker.Record(upstreamName, usage.Usage.PromptTokens, usage.Usage.CompletionTokens, isError)
	} else {
		p.tracker.Record(upstreamName, 0, 0, isError)
	}

	if !isError && p.cache != nil && cacheKey != "" {
		p.cache.Set(cacheKey, resp.StatusCode, resp.Header, respBody)
	}

	for k, vs := range resp.Header {
		if strings.EqualFold(k, "Content-Length") {
			continue
		}
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.Header().Set("X-Cache", "MISS")
	w.Header().Set("X-Gateway-Upstream", upstreamName)
	w.Header().Set("X-Gateway-Failover", fmt.Sprintf("%t", failoverUsed))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(respBody)
}

func (p *Proxy) forward(body []byte, origReq *http.Request, model config.ModelConfig) (*http.Response, string, error) {
	url := model.BaseURL + "/chat/completions"
	req, err := http.NewRequestWithContext(origReq.Context(), http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, model.Name, err
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+model.APIKey)

	for k, vs := range origReq.Header {
		if strings.EqualFold(k, "Authorization") ||
			strings.EqualFold(k, "Content-Type") ||
			strings.EqualFold(k, "Content-Length") ||
			strings.EqualFold(k, "Host") {
			continue
		}
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, model.Name, fmt.Errorf("upstream %s: %w", model.Name, err)
	}
	if resp.StatusCode >= 500 {
		resp.Body.Close()
		return nil, model.Name, fmt.Errorf("upstream %s returned %d", model.Name, resp.StatusCode)
	}
	return resp, model.Name, nil
}

func rewriteModel(body []byte, modelName string) []byte {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return body
	}
	m["model"] = modelName
	out, err := json.Marshal(m)
	if err != nil {
		return body
	}
	return out
}
