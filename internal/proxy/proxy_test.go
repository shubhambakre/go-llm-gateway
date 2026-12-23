package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shubhambakre/go-llm-gateway/internal/config"
	"github.com/shubhambakre/go-llm-gateway/internal/tracking"
)

func okUpstreamHandler(t *testing.T, expectedModel, expectedAuth string, calls *atomic.Int64) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+expectedAuth {
			t.Errorf("expected bearer %s, got %q", expectedAuth, r.Header.Get("Authorization"))
		}
		if len(r.Header.Values("Content-Type")) != 1 {
			t.Errorf("expected single Content-Type header, got %v", r.Header.Values("Content-Type"))
		}
		raw, _ := io.ReadAll(r.Body)
		var req map[string]any
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Errorf("bad JSON body: %v", err)
		}
		if req["model"] != expectedModel {
			t.Errorf("expected rewritten model %q, got %v", expectedModel, req["model"])
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-test","usage":{"prompt_tokens":100,"completion_tokens":50},"choices":[{"message":{"content":"ok"}}]}`))
	}
}

func TestProxy_ModelRewriteAndCostTracking(t *testing.T) {
	var primaryCalls atomic.Int64
	primarySrv := httptest.NewServer(okUpstreamHandler(t, "primary-v2", "pk", &primaryCalls))
	defer primarySrv.Close()

	tr := tracking.NewTracker()
	tr.Register("primary-v2", 0.002, 0.006)
	p := New(config.ModelConfig{Name: "primary-v2", BaseURL: primarySrv.URL, APIKey: "pk"}, nil, tr)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"caller-alias","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer caller-secret")
	rec := httptest.NewRecorder()

	p.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Gateway-Upstream") != "primary-v2" || rec.Header().Get("X-Gateway-Failover") != "false" {
		t.Fatalf("unexpected headers: %v", rec.Header())
	}
	if primaryCalls.Load() != 1 {
		t.Fatalf("expected 1 primary call, got %d", primaryCalls.Load())
	}
	if sum := tr.Summary(); sum["total_cost_usd"] != "0.000500" {
		t.Fatalf("expected cost 0.000500, got %v", sum["total_cost_usd"])
	}
}

func TestProxy_FailoverOn503(t *testing.T) {
	var primaryCalls, fallbackCalls atomic.Int64
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryCalls.Add(1)
		http.Error(w, "upstream unavailable", http.StatusServiceUnavailable)
	}))
	defer primarySrv.Close()

	fallbackSrv := httptest.NewServer(okUpstreamHandler(t, "fallback-mini", "fk", &fallbackCalls))
	defer fallbackSrv.Close()

	tr := tracking.NewTracker()
	tr.Register("primary-v2", 0.005, 0.015)
	tr.Register("fallback-mini", 0.001, 0.002)

	p := New(
		config.ModelConfig{Name: "primary-v2", BaseURL: primarySrv.URL, APIKey: "pk"},
		&config.ModelConfig{Name: "fallback-mini", BaseURL: fallbackSrv.URL, APIKey: "fk"},
		tr,
	)

	start := time.Now()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"any","messages":[]}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	elapsed := time.Since(start)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected failover 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Gateway-Upstream") != "fallback-mini" || rec.Header().Get("X-Gateway-Failover") != "true" {
		t.Fatalf("expected failover headers, got %v", rec.Header())
	}
	if primaryCalls.Load() != 1 || fallbackCalls.Load() != 1 {
		t.Fatalf("expected 1+1 calls, got %d+%d", primaryCalls.Load(), fallbackCalls.Load())
	}
	if elapsed > 200*time.Millisecond {
		t.Fatalf("expected <200ms failover, got %v", elapsed)
	}
}

func TestProxy_FailoverOnTimeout(t *testing.T) {
	var fallbackCalls atomic.Int64
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(500 * time.Millisecond):
		case <-r.Context().Done():
		}
	}))
	defer primarySrv.Close()

	fallbackSrv := httptest.NewServer(okUpstreamHandler(t, "fallback-mini", "fk", &fallbackCalls))
	defer fallbackSrv.Close()

	tr := tracking.NewTracker()
	p := NewWithTimeout(
		config.ModelConfig{Name: "primary-slow", BaseURL: primarySrv.URL, APIKey: "pk"},
		&config.ModelConfig{Name: "fallback-mini", BaseURL: fallbackSrv.URL, APIKey: "fk"},
		tr,
		60*time.Millisecond,
	)

	start := time.Now()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"any","messages":[]}`))
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	elapsed := time.Since(start)

	if rec.Code != http.StatusOK || rec.Header().Get("X-Gateway-Failover") != "true" {
		t.Fatalf("expected timeout failover 200, got %d headers=%v", rec.Code, rec.Header())
	}
	if elapsed > 250*time.Millisecond {
		t.Fatalf("expected timeout failover <250ms, got %v", elapsed)
	}
}

func TestProxy_AllUpstreamsFailReturnsValidJSON502(t *testing.T) {
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusBadGateway)
	}))
	defer primarySrv.Close()

	p := New(config.ModelConfig{Name: `bad"model`, BaseURL: primarySrv.URL, APIKey: "pk"}, nil, tracking.NewTracker())
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"x"}`))
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("error body must be valid JSON even with quotes: %v raw=%q", err, rec.Body.String())
	}
	if !strings.Contains(body["error"], "upstream error") {
		t.Fatalf("unexpected error body: %v", body)
	}
}

func TestProxy_LocalLatencySummary(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping latency summary in -short mode")
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
	}))
	defer upstream.Close()

	p := New(config.ModelConfig{Name: "m", BaseURL: upstream.URL, APIKey: "k"}, nil, tracking.NewTracker())
	payload := []byte(`{"model":"m","messages":[{"role":"user","content":"bench"}]}`)

	const n = 200
	durations := make([]time.Duration, n)
	for i := 0; i < n; i++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(payload))
		rec := httptest.NewRecorder()
		t0 := time.Now()
		p.ServeHTTP(rec, req)
		durations[i] = time.Since(t0)
		if rec.Code != http.StatusOK {
			t.Fatalf("iter %d status %d", i, rec.Code)
		}
	}
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	p50 := durations[n/2]
	p99 := durations[int(float64(n)*0.99)]
	t.Logf("%s", fmt.Sprintf("BENCH loopback n=%d p50=%v p99=%v", n, p50, p99))
}
