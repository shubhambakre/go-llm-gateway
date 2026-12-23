package tracking

import (
	"sync"
	"testing"
)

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

	sum := tr.Summary()
	if sum["total_cost_usd"] != "0.200000" {
		t.Fatalf("expected total_cost_usd=0.200000, got %v", sum["total_cost_usd"])
	}
}
