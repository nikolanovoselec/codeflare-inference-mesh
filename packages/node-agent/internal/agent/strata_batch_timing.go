package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

// Only the fields used for the diagnostic are decoded from native telemetry.
type strataTimingSnapshot struct {
	Instance struct {
		ID    string `json:"id"`
		State string `json:"state"`
	} `json:"instance"`
	Activity struct {
		LastSeq *uint64 `json:"last_seq"`
		Events  []struct {
			Seq   uint64  `json:"seq"`
			ID    string  `json:"request_id"`
			Phase string  `json:"event"`
			At    float64 `json:"at"`
		} `json:"events"`
	} `json:"activity"`
	Work struct {
		Requests []struct {
			ID   string `json:"id"`
			Slot *int   `json:"slot"`
		} `json:"requests"`
	} `json:"work"`
}

type strataTimingRow struct {
	Order        int    `json:"order"`
	Slot         *int   `json:"slot,omitempty"`
	QueuedMS     int64  `json:"queuedMs"`
	ReadingMS    *int64 `json:"readingMs,omitempty"`
	FirstTokenMS *int64 `json:"firstTokenMs,omitempty"`
}

type strataBatchTiming struct {
	since    time.Time
	seq      uint64
	capacity int
	invalid  bool
	ids      []string
	rows     []strataTimingRow
}

// Observe the exclusive lease window, not a purported join with Mesh stream IDs.
// A missed event window or extra queue activity makes the timeline ambiguous.
func (t *strataBatchTiming) observe(s strataTimingSnapshot, now time.Time) bool {
	if t.invalid || s.Activity.LastSeq == nil || len(s.Activity.Events) > 32 || len(s.Work.Requests) > 50 {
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
		if e.Seq != t.seq+1 || e.Seq > *s.Activity.LastSeq {
			t.invalid = true
			return false
		}
		t.seq = e.Seq
		if e.Phase != "queued" && e.Phase != "reading" && e.Phase != "first_token" {
			continue
		}
		ms := e.At*1000 - float64(t.since.UnixMilli())
		if !(ms >= 0 && ms <= float64(now.Sub(t.since).Milliseconds()+1)) || len(e.ID) != 12 {
			t.invalid = true
			return false
		}
		offset := int64(ms)
		index := t.index(e.ID)
		if e.Phase == "queued" {
			if index >= 0 || len(t.rows) == t.capacity {
				t.invalid = true
				return false
			}
			t.ids = append(t.ids, e.ID)
			t.rows = append(t.rows, strataTimingRow{Order: len(t.rows) + 1, QueuedMS: offset})
			continue
		}
		if index < 0 || offset < t.rows[index].QueuedMS {
			t.invalid = true
			return false
		}
		row := &t.rows[index]
		if e.Phase == "reading" && row.ReadingMS == nil && row.FirstTokenMS == nil {
			row.ReadingMS = &offset
		}
		if e.Phase == "first_token" && row.FirstTokenMS == nil {
			if row.ReadingMS != nil && offset < *row.ReadingMS {
				t.invalid = true
				return false
			}
			row.FirstTokenMS = &offset
		}
	}
	if t.seq != *s.Activity.LastSeq {
		t.invalid = true
		return false
	}
	for _, request := range s.Work.Requests {
		if index := t.index(request.ID); index >= 0 && request.Slot != nil && *request.Slot >= 0 && *request.Slot < 4 {
			row := &t.rows[index]
			if row.Slot == nil {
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

func serveProxyBatchTiming(w http.ResponseWriter, r *http.Request, g *activeRequestGeneration, id string) {
	g.mu.Lock()
	b := g.batch
	if b == nil || b.id != id || !b.ready || !b.started || g.retired || b.ctx.Err() != nil {
		g.mu.Unlock()
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if b.timing == nil {
		g.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	g.mu.Unlock()

	ctx, cancel := context.WithTimeout(b.ctx, proxyBatchProbeTimeout)
	defer cancel()
	stopOnDisconnect := context.AfterFunc(r.Context(), cancel)
	defer stopOnDisconnect()
	snapshot, ok := b.target.Timing(ctx)

	g.mu.Lock()
	var rows []strataTimingRow
	current := g.batch == b && !g.retired && b.ctx.Err() == nil
	if ok && current && b.timing.observe(snapshot, time.Now()) {
		rows = append(rows, b.timing.rows...)
	}
	invalid := b.timing.invalid
	g.mu.Unlock()
	if !current {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if !ok || invalid {
		w.WriteHeader(http.StatusConflict)
		return
	}
	if len(rows) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(struct {
		Requests []strataTimingRow `json:"requests"`
	}{rows})
}
