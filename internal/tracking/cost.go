// Package tracking records token usage and computes running cost per model.
package tracking

import (
	"fmt"
	"sync"
	"sync/atomic"
)

// Usage holds cumulative token and cost counters for one model.
type Usage struct {
	Model       string
	InputTokens  atomic.Int64
	OutputTokens atomic.Int64
	Requests     atomic.Int64
	Errors       atomic.Int64

	costPer1KIn  float64
	costPer1KOut float64
	mu           sync.RWMutex
}

// Record adds a completed request's token counts to the running totals.
func (u *Usage) Record(inputTokens, outputTokens int, isError bool) {
	u.InputTokens.Add(int64(inputTokens))
	u.OutputTokens.Add(int64(outputTokens))
	u.Requests.Add(1)
	if isError {
		u.Errors.Add(1)
	}
}

// TotalCostUSD returns the estimated total spend based on configured token prices.
func (u *Usage) TotalCostUSD() float64 {
	in := float64(u.InputTokens.Load()) / 1000.0 * u.costPer1KIn
	out := float64(u.OutputTokens.Load()) / 1000.0 * u.costPer1KOut
	return in + out
}

// Snapshot returns a point-in-time summary safe for JSON serialisation.
func (u *Usage) Snapshot() map[string]any {
	return map[string]any{
		"model":          u.Model,
		"requests":       u.Requests.Load(),
		"errors":         u.Errors.Load(),
		"input_tokens":   u.InputTokens.Load(),
		"output_tokens":  u.OutputTokens.Load(),
		"total_cost_usd": fmt.Sprintf("%.6f", u.TotalCostUSD()),
	}
}

// Tracker manages per-model Usage counters.
type Tracker struct {
	mu     sync.RWMutex
	models map[string]*Usage
}

// NewTracker returns an initialised Tracker.
func NewTracker() *Tracker {
	return &Tracker{models: make(map[string]*Usage)}
}

// Register pre-creates a Usage entry for a named model with its token prices.
func (t *Tracker) Register(name string, costPer1KIn, costPer1KOut float64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.models[name] = &Usage{
		Model:        name,
		costPer1KIn:  costPer1KIn,
		costPer1KOut: costPer1KOut,
	}
}

// Record adds usage data for the given model, auto-registering if unknown.
func (t *Tracker) Record(model string, inputTokens, outputTokens int, isError bool) {
	t.mu.RLock()
	u, ok := t.models[model]
	t.mu.RUnlock()

	if !ok {
		t.mu.Lock()
		u = &Usage{Model: model}
		t.models[model] = u
		t.mu.Unlock()
	}
	u.Record(inputTokens, outputTokens, isError)
}

// Summary returns snapshots for all tracked models plus a grand total.
func (t *Tracker) Summary() map[string]any {
	t.mu.RLock()
	defer t.mu.RUnlock()

	models := make([]map[string]any, 0, len(t.models))
	var totalCost float64
	for _, u := range t.models {
		models = append(models, u.Snapshot())
		totalCost += u.TotalCostUSD()
	}
	return map[string]any{
		"models":          models,
		"total_cost_usd":  fmt.Sprintf("%.6f", totalCost),
	}
}
