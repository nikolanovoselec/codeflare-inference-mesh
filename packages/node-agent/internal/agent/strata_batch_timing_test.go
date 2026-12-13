package agent

import (
	"encoding/json"
	"slices"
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
	if err := json.Unmarshal([]byte(`{"work":{"requests":[{"id":"aabbccddeeff","slot":0}]}}`), &snapshot); err != nil {
		t.Fatal(err)
	}
	snapshot.Work.Requests = slices.Repeat(snapshot.Work.Requests, 51)
	if !timing.observe(snapshot, at.Add(2*time.Millisecond)) || len(timing.rows) != 1 || timing.rows[0].QueuedMS != 0 || timing.rows[0].FirstTokenMS != nil || timing.rows[0].Slot != nil {
		t.Fatalf("expected queue evidence without conflicting first-token time or oversized slot data: %+v", timing.rows)
	}
	if err := json.Unmarshal([]byte(`{"activity":{"last_seq":5,"events":[{"seq":5,"request_id":"aabbccddeeff","event":"reading","at":1700000000.013}]}}`), &snapshot); err != nil {
		t.Fatal(err)
	}
	if timing.observe(snapshot, at.Add(3*time.Millisecond)) {
		t.Fatal("an attribution gap must still invalidate the whole timeline")
	}
}

func TestREQOBS018TimingRejectsMalformedQueueEvidence(t *testing.T) {
	start := time.Unix(1_700_000_000, 0)
	timing := strataBatchTiming{since: start, capacity: 2}
	var snapshot strataTimingSnapshot
	if err := json.Unmarshal([]byte(`{"activity":{"last_seq":2,"events":[{"seq":1,"request_id":"aabbccddeeff","event":"queued","at":1700000000.001},{"seq":2,"request_id":"ffeeddccbbaa","event":"queued","at":"bad"}]}}`), &snapshot); err != nil {
		t.Fatal(err)
	}
	if timing.observe(snapshot, start.Add(time.Second)) {
		t.Fatal("an invalid required queue timestamp must invalidate the timeline")
	}
}

func TestREQOBS018TimingAcceptsRollingReplay(t *testing.T) {
	start := time.Unix(1_700_000_000, 0)
	timing := strataBatchTiming{since: start, capacity: 1}
	for _, activity := range []string{
		`{"last_seq":1,"events":[{"seq":1,"request_id":"aabbccddeeff","event":"queued","at":1700000000.001}]}`,
		`{"last_seq":3,"events":[{"seq":1,"request_id":"aabbccddeeff","event":"queued","at":1700000000.001},{"seq":2,"request_id":"aabbccddeeff","event":"admitted"},{"seq":3,"request_id":"aabbccddeeff","event":"first_token","at":1700000000.011}]}`,
	} {
		var snapshot strataTimingSnapshot
		if err := json.Unmarshal([]byte(`{"activity":`+activity+`}`), &snapshot); err != nil {
			t.Fatal(err)
		}
		if !timing.observe(snapshot, start.Add(time.Second)) {
			t.Fatal("rolling replay should preserve the timeline")
		}
	}
	if len(timing.rows) != 1 || timing.rows[0].FirstTokenMS == nil {
		t.Fatal("rolling replay should contribute the new phase to the original row")
	}
}
