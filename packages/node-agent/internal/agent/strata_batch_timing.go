package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// Only the fields used for the diagnostic are decoded from native telemetry.
type strataTimingSnapshot struct {
	Activity struct {
		LastSeq *uint64 `json:"last_seq"`
		Events  []struct {
			Seq   uint64          `json:"seq"`
			ID    string          `json:"request_id"`
			Phase string          `json:"event"`
			At    json.RawMessage `json:"at"`
		} `json:"events"`
	} `json:"activity"`
	Work struct {
		Requests []json.RawMessage `json:"requests"`
	} `json:"work"`
}

// Validate sample-local attribution before publication or historical replay.
// Continuity with the active lease is checked separately by observe.
func (s strataTimingSnapshot) validActivity(observedAt float64) bool {
	if s.Activity.LastSeq == nil || len(s.Activity.Events) > 32 {
		return false
	}
	var previous uint64
	for _, event := range s.Activity.Events {
		if event.Seq == 0 || event.Seq > *s.Activity.LastSeq ||
			(previous != 0 && event.Seq-1 != previous) || strings.TrimSpace(event.Phase) == "" {
			return false
		}
		previous = event.Seq
		if event.Phase == "queued" {
			timestamp, ok := strataEventTimestamp(event.At)
			if !ok || timestamp > observedAt || len(event.ID) != 12 {
				return false
			}
		}
	}
	return true
}

func strataEventTimestamp(raw json.RawMessage) (float64, bool) {
	var timestamp float64
	ok := json.Unmarshal(raw, &timestamp) == nil && timestamp > 0
	return timestamp, ok
}

type strataTimingSample struct {
	at        time.Time
	invalidAt time.Time // Most recent malformed required metadata for this instance.
	snapshot  strataTimingSnapshot
}

const strataTimingFreshness = 3 * time.Second
const strataTimingRetention = 10 * time.Second

func freshBatchSample(target LongContextTarget, now time.Time) *strataTimingSample {
	if target.Timing == nil || target.Context.Err() != nil {
		return nil
	}
	sample := target.Timing()
	if sample == nil || sample.snapshot.Activity.LastSeq == nil || sample.at.After(now) || now.Sub(sample.at) > strataTimingFreshness {
		return nil
	}
	return sample
}

type strataTimingRow struct {
	Order        int    `json:"order"`
	Slot         *int   `json:"slot,omitempty"`
	QueuedMS     int64  `json:"queuedMs"`
	ReadingMS    *int64 `json:"readingMs,omitempty"`
	FirstTokenMS *int64 `json:"firstTokenMs,omitempty"`
}

type strataBatchTiming struct {
	since         time.Time
	seq           uint64
	capacity      int
	invalid       bool
	ids           []string
	rows          []strataTimingRow
	phases        [4][3]float64
	phaseConflict [4][3]bool
	slotConflict  [4]bool
}

// Observe the exclusive lease window, not a purported join with Mesh stream IDs.
// A missed event window or extra queue activity makes the timeline ambiguous.
func (t *strataBatchTiming) observe(s strataTimingSnapshot, now time.Time) bool {
	origin := float64(t.since.UnixNano()) / 1e9
	observedAt := float64(now.UnixNano()) / 1e9
	if t.invalid || !s.validActivity(observedAt) {
		t.invalid = true
		return false
	}
	if *s.Activity.LastSeq < t.seq {
		t.invalid = true
		return false
	}
	for _, e := range s.Activity.Events {
		if e.Seq <= t.seq {
			continue
		}
		if e.Seq != t.seq+1 {
			t.invalid = true
			return false
		}
		t.seq = e.Seq
		if e.Phase != "queued" && e.Phase != "reading" && e.Phase != "first_token" {
			continue
		}
		// Decode the timestamp locally; only a queue event requires it for attribution.
		timestamp, validTime := strataEventTimestamp(e.At)
		// Compare on the same clock before quantizing the public offset.
		index := t.index(e.ID)
		if validTime && timestamp < origin && index < 0 {
			continue // between the cached baseline and verified admission
		}
		inWindow := validTime && timestamp >= origin && timestamp <= observedAt
		if e.Phase == "queued" {
			if !inWindow || index >= 0 || len(t.rows) == t.capacity {
				t.invalid = true
				return false
			}
			t.ids = append(t.ids, e.ID)
			t.phases[len(t.rows)][0] = timestamp
			t.rows = append(t.rows, strataTimingRow{Order: len(t.rows) + 1, QueuedMS: int64((timestamp - origin) * 1000)})
			continue
		}
		if index < 0 {
			t.invalid = true
			return false
		}
		phases, conflicts := &t.phases[index], &t.phaseConflict[index]
		row := &t.rows[index]
		phase, field := 1, &row.ReadingMS
		if e.Phase == "first_token" {
			phase, field = 2, &row.FirstTokenMS
		}
		if conflicts[phase] {
			continue
		}
		if !inWindow || timestamp < phases[0] || (phases[phase] != 0 && phases[phase] != timestamp) {
			conflicts[phase], *field = true, nil
			continue
		}
		offset := int64((timestamp - origin) * 1000)
		phases[phase], *field = timestamp, &offset
		if row.ReadingMS != nil && row.FirstTokenMS != nil && phases[1] > phases[2] {
			conflicts[1], conflicts[2] = true, true
			row.ReadingMS, row.FirstTokenMS = nil, nil
		}
	}
	if t.seq != *s.Activity.LastSeq {
		t.invalid = true
		return false
	}
	if len(s.Work.Requests) > 50 {
		return len(t.rows) > 0 // Slot observations have an independent bound.
	}
	for _, raw := range s.Work.Requests {
		var request struct {
			ID   string `json:"id"`
			Slot *int   `json:"slot"`
		}
		if json.Unmarshal(raw, &request) != nil {
			continue
		}
		if index := t.index(request.ID); index >= 0 && request.Slot != nil && *request.Slot >= 0 && *request.Slot < 4 {
			row := &t.rows[index]
			if row.Slot != nil && *row.Slot != *request.Slot {
				t.slotConflict[index] = true
				row.Slot = nil
			}
			if !t.slotConflict[index] {
				row.Slot = request.Slot
			}
		}
	}
	return len(t.rows) > 0
}

func (t *strataBatchTiming) index(id string) int {
	for i, observed := range t.ids {
		if id == observed {
			return i
		}
	}
	return -1
}

type completedStrataTiming struct {
	id     string
	ctx    context.Context
	until  time.Time
	rows   []strataTimingRow
}

func (b *proxyBatch) timingRows(now time.Time) ([]strataTimingRow, bool) {
	if b.timing == nil || !b.started || b.ctx.Err() != nil {
		return nil, false
	}
	if sample := b.target.Timing(); sample != nil {
		if !sample.invalidAt.IsZero() && !sample.invalidAt.Before(b.timing.since) {
			b.timing.invalid = true
		} else if sample.snapshot.Activity.LastSeq != nil && !sample.at.After(now) && now.Sub(sample.at) <= strataTimingFreshness {
			b.timing.observe(sample.snapshot, sample.at)
		}
	}
	if b.timing.invalid {
		return nil, true
	}
	return append([]strataTimingRow(nil), b.timing.rows...), false
}

// Called under the generation lock while the lease is still exclusive. Keep
// one sanitized result, not a reservation or a handle to native telemetry.
func (g *activeRequestGeneration) retainBatchTiming(b *proxyBatch, now time.Time) {
	rows, _ := b.timingRows(now)
	if !g.retired && len(rows) != 0 {
		g.completedTiming = completedStrataTiming{id: b.id, ctx: b.target.Context, until: now.Add(strataTimingRetention), rows: rows}
	}
}

func serveProxyBatchTiming(w http.ResponseWriter, r *http.Request, g *activeRequestGeneration, id string) {
	release := r.Method == http.MethodDelete
	g.mu.Lock()
	var rows []strataTimingRow
	status := http.StatusNoContent
	now := time.Now()
	if b := g.batch; b != nil && b.id == id && !g.retired {
		if b.ready && r.Header.Get(proxyBatchTimingHeader) == "1" {
			var invalid bool
			rows, invalid = b.timingRows(now)
			if invalid && !release {
				status = http.StatusConflict
			}
		}
		if release {
			b.remaining = 0
			g.pruneBatchLocked(now)
		}
	} else if c := g.completedTiming; !g.retired && c.id == id && now.Before(c.until) && c.ctx.Err() == nil && r.Header.Get(proxyBatchTimingHeader) == "1" {
		rows = c.rows
		if release {
			g.completedTiming = completedStrataTiming{}
		}
	} else if !release {
		status = http.StatusNotFound
	}
	g.mu.Unlock()
	if len(rows) == 0 {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(struct {
		Requests []strataTimingRow `json:"requests"`
	}{rows})
}
