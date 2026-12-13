package agent

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type testBatchTarget struct {
	staticTarget
	ctx  context.Context
	idle func(context.Context) (bool, error)
}

func (p testBatchTarget) LongContextTarget(profile string, version int) (LongContextTarget, bool) {
	if profile != "compact" || version != 22 {
		return LongContextTarget{}, false
	}
	return LongContextTarget{URL: p.TargetURL(), Context: p.ctx, Idle: p.idle}, true
}

type deadlineRecorder struct {
	*httptest.ResponseRecorder
}

type deadlineHook struct {
	*httptest.ResponseRecorder
	hook func(time.Time)
}

func (w deadlineHook) SetWriteDeadline(d time.Time) error {
	w.hook(d)
	return nil
}

func (w deadlineRecorder) SetWriteDeadline(time.Time) error { return nil }

// Models a downstream that cannot consume any body bytes. The recording
// writer only unblocks a failed write if the proxy installed a finite deadline.
type backpressuredWriter struct {
	*httptest.ResponseRecorder
	deadline time.Time
	writes   int
}

func (w *backpressuredWriter) SetWriteDeadline(d time.Time) error {
	w.deadline = d
	return nil
}

func (w *backpressuredWriter) Write(b []byte) (int, error) {
	w.writes++
	if d := time.Until(w.deadline); d > 0 && d <= 15*time.Minute {
		return 0, context.DeadlineExceeded
	}
	return w.ResponseRecorder.Write(b)
}

func makeBatchRequest(ctx context.Context, method, path, batch string) *http.Request {
	r := httptest.NewRequestWithContext(ctx, method, path, nil)
	r.Header.Set("authorization", "Bearer upstream")
	if batch != "" {
		r.Header.Set("x-inference-mesh-batch", batch)
	}
	if method == http.MethodPut {
		r.Header.Set("x-inference-mesh-batch-streams", "1")
		r.Header.Set("x-inference-mesh-batch-profile", "compact")
		r.Header.Set("x-inference-mesh-batch-version", "22")
	}
	return r
}

func TestREQAPI009ProxyReservesLiveIdleNode(t *testing.T) {
	entered := make(chan struct{}, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-inference-mesh-batch") != "" {
			t.Error("internal admission header reached runtime")
		}
		if r.Header.Get("accept") == "text/event-stream" {
			entered <- struct{}{}
			<-r.Context().Done()
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	var runtimeBusy atomic.Bool
	proxy, err := ProxyHandler(testBatchTarget{
		staticTarget: staticTarget(upstream.URL), ctx: t.Context(),
		idle: func(context.Context) (bool, error) { return !runtimeBusy.Load(), nil },
	}, "upstream", &ActiveCounter{})
	if err != nil {
		t.Fatal(err)
	}
	const path = "/internal/long-context"
	const chat = "/v1/chat/completions"
	a, b := strings.Repeat("a", 32), strings.Repeat("b", 32)
	send := func(ctx context.Context, method, path, batch string, hold bool) int {
		r := makeBatchRequest(ctx, method, path, batch)
		if hold {
			r.Header.Set("accept", "text/event-stream")
		}
		w := httptest.NewRecorder()
		proxy.ServeHTTP(deadlineRecorder{w}, r)
		return w.Code
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	check := func(got, want int) {
		t.Helper()
		if got != want {
			t.Fatalf("status %d, want %d", got, want)
		}
	}
	hold := func(batch string) func() {
		requestCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); send(requestCtx, http.MethodPost, chat, batch, true) }()
		select {
		case <-entered:
		case <-done:
			cancel()
			t.Fatal("request never reached upstream")
		}
		return func() { cancel(); <-done }
	}
	finish := hold("")
	defer finish()
	check(send(ctx, http.MethodPut, path, a, false), 409)
	finish()
	runtimeBusy.Store(true)
	check(send(ctx, http.MethodPut, path, a, false), 409)
	runtimeBusy.Store(false)

	statuses := make(chan int, 2)
	go func() { statuses <- send(ctx, http.MethodPut, path, a, false) }()
	go func() { statuses <- send(ctx, http.MethodPut, path, b, false) }()
	first, second := <-statuses, <-statuses
	if !((first == 204 && second == 409) || (first == 409 && second == 204)) {
		t.Fatalf("concurrent reservations: %d / %d", first, second)
	}
	check(send(ctx, http.MethodPost, chat, "", false), 409)
	check(send(ctx, http.MethodDelete, path, a, false), 204)
	check(send(ctx, http.MethodDelete, path, b, false), 204)
	check(send(ctx, http.MethodPost, chat, "", false), 200)

	check(send(ctx, http.MethodPut, path, a, false), 204)
	finish = hold(a)
	runtimeBusy.Store(true)
	defer finish()
	check(send(ctx, http.MethodPost, chat, a, false), 409)
	check(send(ctx, http.MethodDelete, path, a, false), 204)
	check(send(ctx, http.MethodPost, chat, "", false), 409)
	finish()
	check(send(ctx, http.MethodPost, chat, "", false), 409)
	runtimeBusy.Store(false)
	wait := time.NewTicker(10*time.Millisecond)
	defer wait.Stop()
	for send(ctx, http.MethodPost, chat, "", false) != 200 {
		select {
		case <-wait.C:
		case <-ctx.Done():
			t.Fatal("ordinary inference remained blocked after runtime drained")
		}
	}
	check(send(ctx, http.MethodPost, chat, a, false), 409)

	check(send(ctx, http.MethodPut, path, b, false), 204)
	check(send(ctx, http.MethodPost, chat, b, false), 200)
	for send(ctx, http.MethodPost, chat, "", false) != 200 {
		select {
		case <-wait.C:
		case <-ctx.Done():
			t.Fatal("ordinary inference remained blocked after successful batch")
		}
	}
}

func TestREQAPI009ProxyBatchLeaseExpiresAndRequiresBearer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		proxy, err := ProxyHandler(testBatchTarget{staticTarget("http://localhost:4600"), t.Context(), func(context.Context) (bool, error) { return true, nil }}, "upstream", &ActiveCounter{})
		if err != nil {
			t.Fatal(err)
		}
		reserve := func(id, auth string, want int) {
			t.Helper()
			r := httptest.NewRequest(http.MethodPut, "/internal/long-context", nil)
			if auth != "" {
				r.Header.Set("authorization", auth)
			}
			r.Header.Set("x-inference-mesh-batch", id)
			r.Header.Set("x-inference-mesh-batch-streams", "4")
			r.Header.Set("x-inference-mesh-batch-profile", "compact")
			r.Header.Set("x-inference-mesh-batch-version", "22")
			w := httptest.NewRecorder()
			proxy.ServeHTTP(w, r)
			if w.Code != want {
				t.Fatalf("reservation status %d, want %d", w.Code, want)
			}
		}
		a, b := strings.Repeat("a", 32), strings.Repeat("b", 32)
		reserve(a, "", http.StatusUnauthorized)
		reserve(a, "Bearer upstream", http.StatusNoContent)
		reserve(b, "Bearer upstream", http.StatusConflict)
		time.Sleep(15 * time.Minute)
		reserve(b, "Bearer upstream", http.StatusNoContent)
	})
}

func TestREQAPI009ProxyRejectsStaleOrUnverifiedBatch(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var unavailable atomic.Bool
	var forwarded atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		forwarded.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	proxy, err := ProxyHandler(testBatchTarget{staticTarget(upstream.URL), ctx, func(context.Context) (bool, error) {
		if unavailable.Load() {
			return false, errors.New("status unavailable")
		}
		return true, nil
	}}, "upstream", &ActiveCounter{})
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("a", 32)
	send := func(method, path, version string, want int) {
		t.Helper()
		r := makeBatchRequest(t.Context(), method, path, id)
		if version != "" {
			r.Header.Set("x-inference-mesh-batch-version", version)
		}
		w := httptest.NewRecorder()
		proxy.ServeHTTP(deadlineRecorder{w}, r)
		if w.Code != want {
			t.Fatalf("status %d, want %d", w.Code, want)
		}
	}
	send(http.MethodPut, "/internal/long-context", "21", 409)
	unavailable.Store(true)
	send(http.MethodPut, "/internal/long-context", "22", 503)
	unavailable.Store(false)
	send(http.MethodPut, "/internal/long-context", "22", 204)
	w := httptest.NewRecorder()
	reserved := false
	proxy.ServeHTTP(deadlineHook{w, func(deadline time.Time) {
		if !deadline.IsZero() {
			reserved = deadline.After(time.Now()) && time.Until(deadline) <= 15*time.Minute
			cancel() // The serving runtime is withdrawn after admission, before forwarding.
		}
	}}, makeBatchRequest(t.Context(), http.MethodPost, "/v1/chat/completions", id))
	if !reserved || w.Code != 409 || forwarded.Load() != 0 {
		t.Fatalf("stale dispatch: downstream deadline=%t status=%d forwarded=%d", reserved, w.Code, forwarded.Load())
	}
}

func TestREQAPI009ProxyBoundsReservedResponseWrites(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("stream data"))
	}))
	defer upstream.Close()
	proxy, err := ProxyHandler(testBatchTarget{
		staticTarget(upstream.URL), t.Context(), func(context.Context) (bool, error) { return true, nil },
	}, "upstream", &ActiveCounter{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	id := strings.Repeat("a", 32)
	reserved := httptest.NewRecorder()
	proxy.ServeHTTP(reserved, makeBatchRequest(ctx, http.MethodPut, "/internal/long-context", id))
	if reserved.Code != 204 {
		t.Fatalf("reservation status %d", reserved.Code)
	}
	blocked := &backpressuredWriter{ResponseRecorder: httptest.NewRecorder()}
	func() {
		defer func() {
			if failure := recover(); failure != nil && failure != http.ErrAbortHandler {
				panic(failure)
			}
		}()
		proxy.ServeHTTP(blocked, makeBatchRequest(ctx, http.MethodPost, "/v1/chat/completions", id))
	}()
	if blocked.writes == 0 || blocked.Body.Len() != 0 || !blocked.deadline.IsZero() {
		t.Fatal("reserved write did not expire or its deadline was not cleared")
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		ordinary := httptest.NewRecorder()
		proxy.ServeHTTP(ordinary, makeBatchRequest(ctx, http.MethodPost, "/v1/chat/completions", ""))
		if ordinary.Code == 200 && ordinary.Body.String() == "stream data" {
			return
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("reserved response stranded ordinary inference")
		}
	}
}
