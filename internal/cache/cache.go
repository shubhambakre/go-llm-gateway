// Package cache provides a thread-safe in-memory cache for LLM responses.
package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"sync"
	"time"
)

// Entry represents a cached HTTP response.
type Entry struct {
	StatusCode int
	Header     http.Header
	Body       []byte
	ExpiresAt  time.Time
}

// Stats captures cache performance metrics.
type Stats struct {
	Hits   int64 `json:"hits"`
	Misses int64 `json:"misses"`
	Items  int   `json:"items"`
}

// Cache is a thread-safe in-memory response cache.
type Cache struct {
	mu      sync.RWMutex
	entries map[string]Entry
	ttl     time.Duration
	hits    int64
	misses  int64
}

// New creates a new Cache with the given TTL.
func New(ttl time.Duration) *Cache {
	return &Cache{
		entries: make(map[string]Entry),
		ttl:     ttl,
	}
}

// Key computes a deterministic SHA-256 hash of the normalized request payload.
func Key(body []byte) string {
	h := sha256.Sum256(body)
	return hex.EncodeToString(h[:])
}

// Get retrieves an unexpired entry from the cache.
func (c *Cache) Get(key string) (*Entry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	entry, found := c.entries[key]
	if !found {
		c.misses++
		return nil, false
	}

	if time.Now().After(entry.ExpiresAt) {
		delete(c.entries, key)
		c.misses++
		return nil, false
	}

	c.hits++
	return &entry, true
}

// Set stores a response in the cache with the configured TTL.
func (c *Cache) Set(key string, statusCode int, header http.Header, body []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Clone header to avoid external mutations
	headerCopy := make(http.Header)
	for k, v := range header {
		headerCopy[k] = append([]string(nil), v...)
	}

	c.entries[key] = Entry{
		StatusCode: statusCode,
		Header:     headerCopy,
		Body:       body,
		ExpiresAt:  time.Now().Add(c.ttl),
	}
}

// Stats returns current hit/miss/item metrics.
func (c *Cache) Stats() Stats {
	c.mu.RLock()
	defer c.mu.RUnlock()

	return Stats{
		Hits:   c.hits,
		Misses: c.misses,
		Items:  len(c.entries),
	}
}

// Purge removes all items from the cache.
func (c *Cache) Purge() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = make(map[string]Entry)
}
