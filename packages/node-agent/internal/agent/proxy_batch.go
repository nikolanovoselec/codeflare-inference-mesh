package agent

import (
	"context"
	"encoding/hex"
	"net/http"
	"strconv"
	"sync"
	"time"
)

const (
	proxyBatchPath          = "/internal/long-context"
	proxyBatchHeader        = "x-inference-mesh-batch"
	proxyBatchStreamsHeader = "x-inference-mesh-batch-streams"
	proxyBatchTimingHeader  = "x-inference-mesh-batch-timing"
	proxyBatchLifetime      = 15 * time.Minute
	proxyBatchProbeTimeout  = 2 * time.Second
)

// LongContextTarget identifies one live Strata assignment. Revoking readiness
// cancels Context, even when a replacement reuses the same address.
type LongContextTarget struct {
	URL     string
	Context context.Context
	Idle    func(context.Context) (bool, error)
	Timing  func(context.Context) (strataTimingSnapshot, bool)
}

type longContextProvider interface {
	LongContextTarget(profileID string, version int) (LongContextTarget, bool)
}

type proxyBatch struct {
	id         string
	target     LongContextTarget
	ctx        context.Context
	cancel     context.CancelFunc
	expires    time.Time
	remaining int
	ready      bool
	started    bool
	draining   bool
	timing     *strataBatchTiming
}

// All callers hold the same generation lock as ordinary request admission.
// A completed or revoked batch cannot accept more requests. Once its proxy
// handlers exit, wait for the runtime as well, but never beyond the lease.
func (g *activeRequestGeneration) pruneBatchLocked(now time.Time) {
	b := g.batch
	if b == nil || g.value != 0 {
		return
	}
	if g.retired || !now.Before(b.expires) || (!b.started && (b.ctx.Err() != nil || b.remaining == 0)) {
		g.batch = nil
		b.cancel()
		return
	}
	if (b.remaining == 0 || b.ctx.Err() != nil) && !b.draining {
		b.draining = true
		go g.drainBatch(b)
	}
}

func (g *activeRequestGeneration) drainBatch(b *proxyBatch) {
	// Readiness revocation ends forwarding, not drain. The same runtime
	// can become ready again before its abandoned requests have stopped.
	ctx, cancel := context.WithDeadline(context.Background(), b.expires)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		g.mu.Lock()
		current := !g.retired && g.batch == b
		g.mu.Unlock()
		if !current {
			break
		}
		idle, err := probeBatchIdle(ctx, b.target)
		if idle && err == nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.batch == b {
		g.batch = nil
	}
	b.cancel()
}

func probeBatchIdle(ctx context.Context, target LongContextTarget) (bool, error) {
	probe, cancel := context.WithTimeout(ctx, proxyBatchProbeTimeout)
	defer cancel()
	return target.Idle(probe)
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

func (g *activeRequestGeneration) admit(id string, now time.Time) (func(), *proxyBatch) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pruneBatchLocked(now)
	if g.retired {
		return nil, nil
	}
	if g.batch == nil && id == "" {
		return g.beginLocked(), nil
	}
	b := g.batch
	if b == nil || !b.ready || id != b.id || b.remaining == 0 || !now.Before(b.expires) || b.ctx.Err() != nil {
		return nil, nil
	}
	b.remaining--
	b.started = true
	return g.beginLocked(), b
}

// serveProxyBatch runs behind the same private bearer gate as inference.
// Reserve before probing runtime idleness, so a concurrent ordinary request
// cannot enter between the live probe and the first synthetic stream.
func serveProxyBatch(w http.ResponseWriter, r *http.Request, g *activeRequestGeneration, provider RuntimeTargetProvider) {
	if r.Method != http.MethodPut && r.Method != http.MethodDelete && r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	id := r.Header.Get(proxyBatchHeader)
	if _, err := hex.DecodeString(id); len(id) != 32 || err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if g == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if r.Method == http.MethodGet {
		serveProxyBatchTiming(w, r, g, id)
		return
	}
	if r.Method == http.MethodDelete {
		g.mu.Lock()
		if g.batch != nil && g.batch.id == id {
			g.batch.remaining = 0
			g.pruneBatchLocked(time.Now())
		}
		g.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	version, err := strconv.Atoi(r.Header.Get(proxyBatchHeader + "-version"))
	profile := r.Header.Get(proxyBatchHeader + "-profile")
	streams, streamErr := strconv.Atoi(r.Header.Get(proxyBatchStreamsHeader))
	if err != nil || version < 1 || profile == "" || streamErr != nil || (streams != 1 && streams != 4) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	p, ok := provider.(longContextProvider)
	if !ok {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	target, ok := p.LongContextTarget(profile, version)
	if !ok || target.Context == nil || target.Idle == nil || target.URL == "" || target.Context.Err() != nil {
		w.WriteHeader(http.StatusConflict)
		return
	}
	now := time.Now()
	g.mu.Lock()
	g.pruneBatchLocked(now)
	if g.retired || r.Context().Err() != nil || g.value != 0 || g.batch != nil {
		g.mu.Unlock()
		w.WriteHeader(http.StatusConflict)
		return
	}
	expires := now.Add(proxyBatchLifetime)
	ctx, cancel := context.WithDeadline(target.Context, expires)
	b := &proxyBatch{id: id, target: target, ctx: ctx, cancel: cancel, expires: expires, remaining: streams}
	g.batch = b
	g.mu.Unlock()

	probeCtx, stopProbe := context.WithCancel(ctx)
	stopOnDisconnect := context.AfterFunc(r.Context(), stopProbe)
	idle, probeErr := probeBatchIdle(probeCtx, target)
	var timing *strataBatchTiming
	if idle && probeErr == nil && target.Timing != nil && r.Header.Get(proxyBatchTimingHeader) == "1" {
		if snap, ok := target.Timing(probeCtx); ok {
			timing = &strataBatchTiming{since: time.Now(), seq: *snap.Activity.LastSeq, capacity: streams}
		}
	}
	stopOnDisconnect()
	stopProbe()

	g.mu.Lock()
	defer g.mu.Unlock()
	if g.batch != b || b.remaining == 0 || g.retired || ctx.Err() != nil || r.Context().Err() != nil || !idle || probeErr != nil {
		if g.batch == b {
			g.batch = nil
		}
		cancel()
		if probeErr != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
		} else {
			w.WriteHeader(http.StatusConflict)
		}
		return
	}
	b.ready = true
	b.timing = timing
	if timing != nil {
		w.Header().Set(proxyBatchTimingHeader, "1")
	}
	w.Header().Set(proxyBatchHeader+"-verified", id)
	w.WriteHeader(http.StatusNoContent)
}
