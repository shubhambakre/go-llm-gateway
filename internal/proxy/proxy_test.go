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

	"github.com/shubhambakre/go-llm-gateway/internal/cache"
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

func TestProxyUnaryAndCache(t *testing.T) {
	var upstreamHits atomic.Int64
	upstreamServer := httptest.NewServer(okUpstreamHandler(t, "gpt-4o", "test-key", &upstreamHits))
	defer upstreamServer.Close()

	tr := tracking.NewTracker()
	tr.Register("gpt-4o", 0.005, 0.015)
	c := cache.New(1 * time.Minute)
	p := New(config.ModelConfig{Name: "gpt-4o", BaseURL: upstreamServer.URL, APIKey: "test-key"}, nil, tr, c)

	reqBody := []byte(`{"model":"client-model","messages":[{"role":"user","content":"ping"}]}`)
	req1 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("Authorization", "Bearer caller-secret")
	rec1 := httptest.NewRecorder()
	p.ServeHTTP(rec1, req1)

	if rec1.Code != http.StatusOK || rec1.Header().Get("X-Cache") != "MISS" || rec1.Header().Get("X-Gateway-Upstream") != "gpt-4o" {
		t.Fatalf("req1 unexpected: code=%d headers=%v", rec1.Code, rec1.Header())
	}

	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))
	rec2 := httptest.NewRecorder()
	p.ServeHTTP(rec2, req2)

	if rec2.Code != http.StatusOK || rec2.Header().Get("X-Cache") != "HIT" || upstreamHits.Load() != 1 {
		t.Fatalf("req2 unexpected: code=%d cache=%s hits=%d", rec2.Code, rec2.Header().Get("X-Cache"), upstreamHits.Load())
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
	p := New(
		config.ModelConfig{Name: "primary-v2", BaseURL: primarySrv.URL, APIKey: "pk"},
		&config.ModelConfig{Name: "fallback-mini", BaseURL: fallbackSrv.URL, APIKey: "fk"},
		tr,
		nil,
	)

	start := time.Now()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"any","messages":[]}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	elapsed := time.Since(start)

	if rec.Code != http.StatusOK || rec.Header().Get("X-Gateway-Upstream") != "fallback-mini" || rec.Header().Get("X-Gateway-Failover") != "true" {
		t.Fatalf("expected failover headers, got code=%d headers=%v", rec.Code, rec.Header())
	}
	if primaryCalls.Load() != 1 || fallbackCalls.Load() != 1 || elapsed > 200*time.Millisecond {
		t.Fatalf("failover check failed: p=%d f=%d elapsed=%v", primaryCalls.Load(), fallbackCalls.Load(), elapsed)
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

	p := NewWithTimeout(
		config.ModelConfig{Name: "primary-slow", BaseURL: primarySrv.URL, APIKey: "pk"},
		&config.ModelConfig{Name: "fallback-mini", BaseURL: fallbackSrv.URL, APIKey: "fk"},
		tracking.NewTracker(),
		nil,
		60*time.Millisecond,
	)

	start := time.Now()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"any","messages":[]}`))
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("X-Gateway-Failover") != "true" || time.Since(start) > 250*time.Millisecond {
		t.Fatalf("timeout failover failed: code=%d headers=%v", rec.Code, rec.Header())
	}
}

func TestProxy_AllUpstreamsFailReturnsValidJSON502(t *testing.T) {
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusBadGateway)
	}))
	defer primarySrv.Close()

	p := New(config.ModelConfig{Name: `bad"model`, BaseURL: primarySrv.URL, APIKey: "pk"}, nil, tracking.NewTracker(), nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"x"}`))
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || !strings.Contains(body["error"], "upstream error") {
		t.Fatalf("invalid 502 JSON: err=%v raw=%q", err, rec.Body.String())
	}
}

func TestProxyStreamingSSE(t *testing.T) {
	upstreamServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher := w.(http.Flusher)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"chunk1\"}}]}\n\n"))
		flusher.Flush()
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		flusher.Flush()
	}))
	defer upstreamServer.Close()

	p := New(config.ModelConfig{Name: "gpt-4o", BaseURL: upstreamServer.URL, APIKey: "key"}, nil, tracking.NewTracker(), nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader([]byte(`{"stream":true,"messages":[{"role":"user","content":"stream test"}]}`)))
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || rec.Header().Get("X-Cache") != "BYPASS" {
		t.Fatalf("streaming failed: code=%d headers=%v", rec.Code, rec.Header())
	}
	body, _ := io.ReadAll(rec.Body)
	if !bytes.Contains(body, []byte("chunk1")) {
		t.Fatalf("expected chunk1 in streamed body, got %s", string(body))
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

	p := New(config.ModelConfig{Name: "m", BaseURL: upstream.URL, APIKey: "k"}, nil, tracking.NewTracker(), nil)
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
	t.Logf("%s", fmt.Sprintf("BENCH loopback n=%d p50=%v p99=%v", n, durations[n/2], durations[int(float64(n)*0.99)]))
}
