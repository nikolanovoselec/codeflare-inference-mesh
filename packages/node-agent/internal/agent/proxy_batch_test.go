package agent

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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

type proxyWriteSample struct {
	conn     *proxyDeadlineConn
	deadline time.Time
}

type proxyDeadlineListener struct {
	net.Listener
	writes chan proxyWriteSample
}

func (l proxyDeadlineListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &proxyDeadlineConn{Conn: conn, writes: l.writes}, nil
}

type proxyDeadlineConn struct {
	net.Conn
	mu       sync.Mutex
	deadline time.Time
	writes   chan proxyWriteSample
}

func (c *proxyDeadlineConn) SetWriteDeadline(d time.Time) error {
	c.mu.Lock()
	c.deadline = d
	c.mu.Unlock()
	return c.Conn.SetWriteDeadline(d)
}

func (c *proxyDeadlineConn) Write(data []byte) (int, error) {
	if strings.Contains(string(data), "diagnostic-proxy-response") {
		c.mu.Lock()
		c.writes <- proxyWriteSample{c, c.deadline}
		c.mu.Unlock()
	}
	return c.Conn.Write(data)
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
	ready, revoke := context.WithCancel(t.Context())
	defer revoke()
	proxy, err := ProxyHandler(testBatchTarget{
		staticTarget: staticTarget(upstream.URL), ctx: ready,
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
	finish = hold(b)
	defer finish()
	runtimeBusy.Store(true)
	revoke()
	finish()
	// The same serving address can become ready again while work drains.
	check(send(ctx, http.MethodPost, chat, "", false), 409)
	runtimeBusy.Store(false)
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
	const body = "diagnostic-proxy-response"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, body)
	}))
	defer upstream.Close()
	proxy, err := ProxyHandler(testBatchTarget{
		staticTarget(upstream.URL), t.Context(), func(context.Context) (bool, error) { return true, nil },
	}, "upstream", &ActiveCounter{})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(proxy)
	writes := make(chan proxyWriteSample, 8)
	server.Listener = proxyDeadlineListener{server.Listener, writes}
	server.Start()
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	id := strings.Repeat("a", 32)
	send := func(method, path, batch string) (int, string) {
		t.Helper()
		req := makeBatchRequest(ctx, method, path, batch)
		var err error
		req.URL, err = req.URL.Parse(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		req.RequestURI = ""
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(data)
	}
	sample := func() proxyWriteSample {
		t.Helper()
		select {
		case write := <-writes:
			return write
		case <-ctx.Done():
			t.Fatal("server did not flush the response body")
			return proxyWriteSample{}
		}
	}
	if code, _ := send(http.MethodPut, "/internal/long-context", id); code != 204 {
		t.Fatalf("reservation status %d", code)
	}
	if code, got := send(http.MethodPost, "/v1/chat/completions", id); code != 200 || got != body {
		t.Fatalf("reserved response %d: %s", code, got)
	}
	reserved := sample()
	if ttl := time.Until(reserved.deadline); ttl <= 0 || ttl > 15*time.Minute {
		t.Fatalf("reserved HTTP response flushed without a lease deadline: %v", reserved.deadline)
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if code, got := send(http.MethodPost, "/v1/chat/completions", ""); code == 200 && got == body {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("reserved response stranded ordinary inference")
		}
	}
	if ordinary := sample(); ordinary.conn != reserved.conn || !ordinary.deadline.IsZero() {
		t.Fatal("ordinary response did not reuse the connection without the batch deadline")
	}
}
