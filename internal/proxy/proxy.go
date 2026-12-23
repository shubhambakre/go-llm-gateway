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

	"github.com/shubhambakre/go-llm-gateway/internal/config"
	"github.com/shubhambakre/go-llm-gateway/internal/tracking"
)

// Proxy forwards OpenAI-compatible requests to a configured upstream model.
type Proxy struct {
	primary  config.ModelConfig
	fallback *config.ModelConfig
	tracker  *tracking.Tracker
	client   *http.Client
}

// New creates a Proxy with a default 30s upstream timeout.
func New(primary config.ModelConfig, fallback *config.ModelConfig, tracker *tracking.Tracker) *Proxy {
	return NewWithTimeout(primary, fallback, tracker, 30*time.Second)
}

// NewWithTimeout creates a Proxy with an explicit per-attempt upstream timeout.
func NewWithTimeout(primary config.ModelConfig, fallback *config.ModelConfig, tracker *tracking.Tracker, timeout time.Duration) *Proxy {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &Proxy{
		primary:  primary,
		fallback: fallback,
		tracker:  tracker,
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

// ServeHTTP implements http.Handler — forwards the request, failing over once on 5xx/timeout.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "failed to read request body")
		return
	}

	// Rewrite the model field in the body to match the configured upstream model name.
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

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, "failed to read upstream response")
		return
	}

	// Track token usage from the response.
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

	// Forward upstream headers cleanly (skip Content-Length so net/http writes exact byte length).
	for k, vs := range resp.Header {
		if strings.EqualFold(k, "Content-Length") {
			continue
		}
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.Header().Set("X-Gateway-Upstream", upstreamName)
	if failoverUsed {
		w.Header().Set("X-Gateway-Failover", "true")
	} else {
		w.Header().Set("X-Gateway-Failover", "false")
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(respBody)
}

// forward sends body to the given model's upstream endpoint.
func (p *Proxy) forward(body []byte, origReq *http.Request, model config.ModelConfig) (*http.Response, string, error) {
	url := model.BaseURL + "/chat/completions"
	req, err := http.NewRequestWithContext(origReq.Context(), http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, model.Name, err
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+model.APIKey)

	// Forward caller-supplied headers (e.g. trace IDs) while avoiding duplicates/conflicts.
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

// rewriteModel replaces the "model" field in a JSON body with the given name.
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
