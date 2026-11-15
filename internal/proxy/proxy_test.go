package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/shubhambakre/go-llm-gateway/internal/cache"
	"github.com/shubhambakre/go-llm-gateway/internal/config"
	"github.com/shubhambakre/go-llm-gateway/internal/tracking"
)

func TestProxyUnaryAndCache(t *testing.T) {
	upstreamHits := 0
	upstreamServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-test",
			"choices": []map[string]any{
				{"message": map[string]string{"role": "assistant", "content": "Hello world"}},
			},
			"usage": map[string]int{
				"prompt_tokens":     10,
				"completion_tokens": 5,
			},
		})
	}))
	defer upstreamServer.Close()

	cfg := config.ModelConfig{
		Name:    "gpt-4o",
		BaseURL: upstreamServer.URL,
		APIKey:  "test-key",
	}

	tr := tracking.NewTracker()
	tr.Register("gpt-4o", 0.005, 0.015)
	c := cache.New(1 * time.Minute)

	p := New(cfg, nil, tr, c)

	reqBody := []byte(`{"model":"client-model","messages":[{"role":"user","content":"ping"}]}`)

	// First request: Cache MISS, calls upstream
	req1 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))
	rec1 := httptest.NewRecorder()
	p.ServeHTTP(rec1, req1)

	if rec1.Code != http.StatusOK {
		t.Fatalf("request 1: expected 200, got %d", rec1.Code)
	}
	if rec1.Header().Get("X-Cache") != "MISS" {
		t.Fatalf("request 1: expected X-Cache: MISS, got %s", rec1.Header().Get("X-Cache"))
	}
	if upstreamHits != 1 {
		t.Fatalf("expected 1 upstream hit, got %d", upstreamHits)
	}

	// Second request: Cache HIT, skips upstream
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))
	rec2 := httptest.NewRecorder()
	p.ServeHTTP(rec2, req2)

	if rec2.Code != http.StatusOK {
		t.Fatalf("request 2: expected 200, got %d", rec2.Code)
	}
	if rec2.Header().Get("X-Cache") != "HIT" {
		t.Fatalf("request 2: expected X-Cache: HIT, got %s", rec2.Header().Get("X-Cache"))
	}
	if upstreamHits != 1 {
		t.Fatalf("expected upstream hits to remain 1 on cache hit, got %d", upstreamHits)
	}
}

func TestProxyFallbackOnFailure(t *testing.T) {
	primaryServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"upstream overloaded"}`, http.StatusInternalServerError)
	}))
	defer primaryServer.Close()

	fallbackServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-fallback",
			"choices": []map[string]any{
				{"message": map[string]string{"role": "assistant", "content": "from fallback"}},
			},
		})
	}))
	defer fallbackServer.Close()

	primary := config.ModelConfig{Name: "primary-model", BaseURL: primaryServer.URL, APIKey: "p-key"}
	fallback := config.ModelConfig{Name: "fallback-model", BaseURL: fallbackServer.URL, APIKey: "f-key"}

	tr := tracking.NewTracker()
	tr.Register("primary-model", 0.005, 0.015)
	tr.Register("fallback-model", 0.001, 0.002)

	p := New(primary, &fallback, tr, nil)

	reqBody := []byte(`{"messages":[{"role":"user","content":"test"}]}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))
	rec := httptest.NewRecorder()

	p.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK via fallback, got %d", rec.Code)
	}

	body, _ := io.ReadAll(rec.Body)
	if !bytes.Contains(body, []byte("chatcmpl-fallback")) {
		t.Fatalf("expected fallback response, got: %s", string(body))
	}
}

func TestProxyStreamingSSE(t *testing.T) {
	upstreamServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher := w.(http.Flusher)
		w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"chunk1\"}}]}\n\n"))
		flusher.Flush()
		w.Write([]byte("data: [DONE]\n\n"))
		flusher.Flush()
	}))
	defer upstreamServer.Close()

	primary := config.ModelConfig{Name: "gpt-4o", BaseURL: upstreamServer.URL, APIKey: "key"}
	tr := tracking.NewTracker()
	p := New(primary, nil, tr, nil)

	reqBody := []byte(`{"stream":true,"messages":[{"role":"user","content":"stream test"}]}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))
	rec := httptest.NewRecorder()

	p.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if rec.Header().Get("X-Cache") != "BYPASS" {
		t.Errorf("expected X-Cache: BYPASS for streaming, got %s", rec.Header().Get("X-Cache"))
	}
	body, _ := io.ReadAll(rec.Body)
	if !bytes.Contains(body, []byte("chunk1")) {
		t.Fatalf("expected chunk1 in streamed body, got %s", string(body))
	}
}
