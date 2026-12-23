package tracking

import (
	"sync"
	"testing"
)

func TestTrackerRecordAndCost(t *testing.T) {
	tr := NewTracker()
	tr.Register("gpt-4o", 0.01, 0.03)
	tr.Record("gpt-4o", 1000, 2000, false)

	summary := tr.Summary()
	models, ok := summary["models"].([]map[string]any)
	if !ok || len(models) != 1 {
		t.Fatalf("expected 1 model in summary, got %v", summary)
	}
	modelData := models[0]
	if modelData["input_tokens"] != int64(1000) || modelData["output_tokens"] != int64(2000) || modelData["requests"] != int64(1) {
		t.Errorf("unexpected token/request counts: %v", modelData)
	}
	if modelData["total_cost_usd"] != "0.070000" {
		t.Errorf("expected cost 0.070000, got %v", modelData["total_cost_usd"])
	}
}

func TestTracker_ConcurrentAtomicRecord(t *testing.T) {
	tr := NewTracker()
	tr.Register("model-a", 0.001, 0.002)

	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tr.Record("model-a", 1000, 500, false)
		}()
	}
	wg.Wait()

	if sum := tr.Summary(); sum["total_cost_usd"] != "0.200000" {
		t.Fatalf("expected total_cost_usd=0.200000, got %v", sum["total_cost_usd"])
	}
}
