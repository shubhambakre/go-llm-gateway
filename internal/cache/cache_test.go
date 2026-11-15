package cache

import (
	"net/http"
	"testing"
	"time"
)

func TestCacheSetAndGet(t *testing.T) {
	c := New(100 * time.Millisecond)

	key := Key([]byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hello"}]}`))
	hdr := make(http.Header)
	hdr.Set("Content-Type", "application/json")
	body := []byte(`{"id":"chatcmpl-123","choices":[{"message":{"content":"Hi there!"}}]}`)

	// Initial get must miss
	if _, ok := c.Get(key); ok {
		t.Fatal("expected cache miss on empty cache")
	}

	// Store
	c.Set(key, http.StatusOK, hdr, body)

	// Immediate get must hit
	entry, ok := c.Get(key)
	if !ok {
		t.Fatal("expected cache hit after set")
	}
	if entry.StatusCode != http.StatusOK {
		t.Errorf("expected status 200, got %d", entry.StatusCode)
	}
	if string(entry.Body) != string(body) {
		t.Errorf("expected body %s, got %s", string(body), string(entry.Body))
	}
	if entry.Header.Get("Content-Type") != "application/json" {
		t.Errorf("expected Content-Type application/json, got %s", entry.Header.Get("Content-Type"))
	}

	stats := c.Stats()
	if stats.Hits != 1 || stats.Misses != 1 || stats.Items != 1 {
		t.Errorf("unexpected stats: %+v", stats)
	}

	// Wait for expiration
	time.Sleep(120 * time.Millisecond)
	if _, ok := c.Get(key); ok {
		t.Fatal("expected cache miss after TTL expiration")
	}
}

func TestCachePurge(t *testing.T) {
	c := New(1 * time.Minute)
	key := Key([]byte("test"))
	c.Set(key, http.StatusOK, nil, []byte("data"))

	if stats := c.Stats(); stats.Items != 1 {
		t.Fatalf("expected 1 item, got %d", stats.Items)
	}

	c.Purge()
	if stats := c.Stats(); stats.Items != 0 {
		t.Fatalf("expected 0 items after purge, got %d", stats.Items)
	}
}
