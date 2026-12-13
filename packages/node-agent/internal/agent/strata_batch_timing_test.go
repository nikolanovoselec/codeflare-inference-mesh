package agent

import (
	"encoding/json"
	"testing"
	"time"
)

func TestREQOBS018TimingRejectsConflictingPhasesWithoutRoundingBounds(t *testing.T) {
	// Both observations are inside the actual window, even though its endpoints
	// have different fractional offsets from their millisecond boundaries.
	start := time.Unix(1_700_000_000, 900_000)
	at := start.Add(10_800 * time.Microsecond)
	timing := strataBatchTiming{since: start, capacity: 1}
	var snapshot strataTimingSnapshot
	if err := json.Unmarshal([]byte(`{"activity":{"last_seq":2,"events":[{"seq":1,"request_id":"aabbccddeeff","event":"queued","at":1700000000.001},{"seq":2,"request_id":"aabbccddeeff","event":"first_token","at":1700000000.0116}]}}`), &snapshot); err != nil {
		t.Fatal(err)
	}
	if !timing.observe(snapshot, at) || len(timing.rows) != 1 || timing.rows[0].FirstTokenMS == nil || *timing.rows[0].FirstTokenMS != 10 {
		t.Fatalf("expected bounded first-token offset: %+v", timing.rows)
	}
	if err := json.Unmarshal([]byte(`{"activity":{"last_seq":3,"events":[{"seq":3,"request_id":"aabbccddeeff","event":"first_token","at":1700000000.0126}]}}`), &snapshot); err != nil {
		t.Fatal(err)
	}
	if timing.observe(snapshot, at.Add(2*time.Millisecond)) {
		t.Fatal("conflicting first-token times yielded a usable observation")
	}
}
