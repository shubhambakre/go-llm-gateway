package middleware

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"time"
)

// RequestLog is the structured log entry written for every proxied request.
type RequestLog struct {
	Timestamp    string  `json:"timestamp"`
	Method       string  `json:"method"`
	Path         string  `json:"path"`
	ClientIP     string  `json:"client_ip"`
	Model        string  `json:"model,omitempty"`
	PromptTokens int     `json:"prompt_tokens,omitempty"`
	CompTokens   int     `json:"completion_tokens,omitempty"`
	TotalTokens  int     `json:"total_tokens,omitempty"`
	CostUSD      float64 `json:"cost_usd,omitempty"`
	StatusCode   int     `json:"status_code"`
	DurationMS   int64   `json:"duration_ms"`
	Upstream     string  `json:"upstream"`
	Error        string  `json:"error,omitempty"`
}

// responseCapture wraps ResponseWriter to capture status code and body.
type responseCapture struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (rc *responseCapture) WriteHeader(code int) {
	rc.status = code
	rc.ResponseWriter.WriteHeader(code)
}

func (rc *responseCapture) Write(b []byte) (int, error) {
	rc.body.Write(b)
	return rc.ResponseWriter.Write(b)
}

// RequestLogger returns middleware that logs every request as structured JSON.
func RequestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()

		// Buffer the request body so both the logger and the proxy can read it
		var bodyBuf bytes.Buffer
		if r.Body != nil {
			tee := io.TeeReader(r.Body, &bodyBuf)
			r.Body = io.NopCloser(tee)
		}

		rc := &responseCapture{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rc, r)

		elapsed := time.Since(start)
		entry := RequestLog{
			Timestamp:  start.UTC().Format(time.RFC3339),
			Method:     r.Method,
			Path:       r.URL.Path,
			ClientIP:   clientIP(r),
			StatusCode: rc.status,
			DurationMS: elapsed.Milliseconds(),
		}

		// Parse request body for model and token usage
		if bodyBuf.Len() > 0 {
			var req map[string]any
			if err := json.Unmarshal(bodyBuf.Bytes(), &req); err == nil {
				if m, ok := req["model"].(string); ok {
					entry.Model = m
				}
			}
		}

		// Parse response body for usage stats
		if rc.body.Len() > 0 {
			var resp struct {
				Usage *struct {
					PromptTokens     int `json:"prompt_tokens"`
					CompletionTokens int `json:"completion_tokens"`
					TotalTokens      int `json:"total_tokens"`
				} `json:"usage"`
			}
			if err := json.Unmarshal(rc.body.Bytes(), &resp); err == nil && resp.Usage != nil {
				entry.PromptTokens = resp.Usage.PromptTokens
				entry.CompTokens = resp.Usage.CompletionTokens
				entry.TotalTokens = resp.Usage.TotalTokens
			}
		}

		slog.Info("request", "log", entry)
	})
}
