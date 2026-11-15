package tracking

import (
	"testing"
)

func TestTrackerRecordAndCost(t *testing.T) {
	tr := NewTracker()
	// Model with $0.01 per 1K in, $0.03 per 1K out
	tr.Register("gpt-4o", 0.01, 0.03)

	// Record 1000 input tokens and 2000 output tokens
	tr.Record("gpt-4o", 1000, 2000, false)

	summary := tr.Summary()
	models, ok := summary["models"].([]map[string]any)
	if !ok || len(models) != 1 {
		t.Fatalf("expected 1 model in summary, got %v", summary)
	}

	modelData := models[0]
	if modelData["input_tokens"] != int64(1000) {
		t.Errorf("expected 1000 input tokens, got %v", modelData["input_tokens"])
	}
	if modelData["output_tokens"] != int64(2000) {
		t.Errorf("expected 2000 output tokens, got %v", modelData["output_tokens"])
	}
	if modelData["requests"] != int64(1) {
		t.Errorf("expected 1 request, got %v", modelData["requests"])
	}

	// Cost: (1000/1000 * 0.01) + (2000/1000 * 0.03) = 0.01 + 0.06 = 0.070000
	expectedCost := "0.070000"
	if modelData["total_cost_usd"] != expectedCost {
		t.Errorf("expected cost %s, got %v", expectedCost, modelData["total_cost_usd"])
	}
}
