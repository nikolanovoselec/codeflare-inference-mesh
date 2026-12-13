package agent

import (
	"encoding/json"
	"testing"
	"time"
)

func TestREQOBS017StrataDecodeResumesAfterClockRollback(t *testing.T) {
	var observations strataDecodeObservations
	generation := 1
	firstAt := time.Unix(1_700_000_000, 0)
	generating := json.RawMessage(`{"state":"generating"}`)
	first := observations.observe(firstAt, &generation, generating, json.RawMessage(`{"gpu_util":50}`))
	if len(first) != 1 || first[0].ObservedAt != firstAt.UnixMilli() {
		t.Fatalf("expected an initial observation at %v, got %+v", firstAt, first)
	}

	rolledBack := firstAt.Add(-time.Minute)
	samples := observations.observe(rolledBack, &generation, generating, json.RawMessage(`{"gpu_util":0}`))
	if len(samples) != 1 || samples[0].ObservedAt != rolledBack.UnixMilli() || samples[0].GPUUtilPercent == nil || *samples[0].GPUUtilPercent != 0 {
		t.Fatalf("expected only the new observation after clock rollback, got %+v", samples)
	}
}
