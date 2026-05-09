// Package proxy handles forwarding requests to upstream LLM providers.
package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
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

// New creates a Proxy with the given primary and optional fallback model.
func New(primary config.ModelConfig, fallback *config.ModelConfig, tracker *tracking.Tracker) *Proxy {
	return &Proxy{
		primary:  primary,
		fallback: fallback,
		tracker:  tracker,
		client: &http.Client{
			Timeout: 120 * time.Second,
		},
	}
}

// ServeHTTP implements http.Handler — forwards the request, handles fallback on failure.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, `{"error":"failed to read request body"}`, http.StatusBadRequest)
		return
	}

	// Rewrite the model field in the body to match the configured upstream model name.
	body = rewriteModel(body, p.primary.Name)

	resp, upstreamName, err := p.forward(body, r, p.primary)
	if err != nil && p.fallback != nil {
		slog.Warn("primary model failed, trying fallback",
			"primary", p.primary.Name,
			"fallback", p.fallback.Name,
			"error", err,
		)
		body = rewriteModel(body, p.fallback.Name)
		resp, upstreamName, err = p.forward(body, r, *p.fallback)
	}
	if err != nil {
		slog.Error("all upstreams failed", "error", err)
		http.Error(w,
			fmt.Sprintf(`{"error":"upstream error: %s"}`, err.Error()),
			http.StatusBadGateway,
		)
		return
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(resp.Body)

	// Track token usage from the response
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

	// Forward upstream headers and body back to the client
	for k, vs := range resp.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	w.Write(respBody)
}

// forward sends body to the given model's upstream endpoint.
func (p *Proxy) forward(body []byte, origReq *http.Request, model config.ModelConfig) (*http.Response, string, error) {
	url := model.BaseURL + "/chat/completions"
	req, err := http.NewRequestWithContext(origReq.Context(), http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, "", err
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+model.APIKey)

	// Forward caller-supplied headers (e.g. trace IDs) except Authorization
	for k, vs := range origReq.Header {
		if k == "Authorization" {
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
