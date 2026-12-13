package agent

import (
	"encoding/hex"
	"net/http"
	"sync"
	"time"
)

const (
	proxyBatchPath          = "/internal/long-context"
	proxyBatchHeader        = "x-inference-mesh-batch"
	proxyBatchStreamsHeader = "x-inference-mesh-batch-streams"
	proxyBatchLifetime      = 15 * time.Minute
)

type proxyBatch struct {
	id        string
	expires   time.Time
	remaining int
}

// The exclusive gate and ordinary request count share one generation lock.
// A released or expired reservation cannot admit more requests. Keep ordinary
// traffic out until all admitted handlers have returned, including after abort.
func (g *activeRequestGeneration) pruneBatchLocked(now time.Time) {
	if g.batch != nil && g.value == 0 && (g.batch.remaining == 0 || !now.Before(g.batch.expires)) {
		g.batch = nil
	}
}

func (g *activeRequestGeneration) beginLocked() func() {
	g.value++
	return sync.OnceFunc(func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.value--
		g.pruneBatchLocked(time.Now())
	})
}

func (g *activeRequestGeneration) admit(id string, now time.Time) (func(), time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pruneBatchLocked(now)
	if g.batch == nil && id == "" {
		return g.beginLocked(), time.Time{}
	}
	if g.batch == nil || id != g.batch.id || g.batch.remaining == 0 || !now.Before(g.batch.expires) {
		return nil, time.Time{}
	}
	g.batch.remaining--
	return g.beginLocked(), g.batch.expires
}

// serveProxyBatch runs only after the same authenticated private proxy gate as
// inference. It neither forwards a request nor accepts a client-defined lease.
func serveProxyBatch(w http.ResponseWriter, r *http.Request, g *activeRequestGeneration, provider RuntimeTargetProvider) {
	if r.Method != http.MethodPut && r.Method != http.MethodDelete {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	id := r.Header.Get(proxyBatchHeader)
	if len(id) != 32 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if _, err := hex.DecodeString(id); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if g == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	streams := 0
	if r.Method == http.MethodPut {
		switch r.Header.Get(proxyBatchStreamsHeader) {
		case "1":
			streams = 1
		case "4":
			streams = 4
		default:
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if provider.TargetURL() == "" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	g.pruneBatchLocked(now)
	if r.Method == http.MethodDelete {
		if g.batch != nil && g.batch.id == id {
			g.batch.remaining = 0
			g.pruneBatchLocked(now)
		}
	} else {
		if r.Context().Err() != nil || g.value != 0 || g.batch != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		g.batch = &proxyBatch{id: id, expires: now.Add(proxyBatchLifetime), remaining: streams}
	}
	w.WriteHeader(http.StatusNoContent)
}
