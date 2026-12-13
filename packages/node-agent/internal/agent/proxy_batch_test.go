package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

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
	proxy, err := ProxyHandler(upstream.URL, "upstream", &ActiveCounter{})
	if err != nil {
		t.Fatal(err)
	}
	const path = "/internal/long-context"
	const chat = "/v1/chat/completions"
	a, b := strings.Repeat("a", 32), strings.Repeat("b", 32)
	send := func(ctx context.Context, method, path, batch string, hold bool) int {
		r := httptest.NewRequestWithContext(ctx, method, path, nil)
		r.Header.Set("authorization", "Bearer upstream")
		if batch != "" {
			r.Header.Set("x-inference-mesh-batch", batch)
		}
		if method == http.MethodPut {
			r.Header.Set("x-inference-mesh-batch-streams", "1")
		}
		if hold {
			r.Header.Set("accept", "text/event-stream")
		}
		w := httptest.NewRecorder()
		proxy.ServeHTTP(w, r)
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
	defer finish()
	check(send(ctx, http.MethodPost, chat, a, false), 409)
	check(send(ctx, http.MethodDelete, path, a, false), 204)
	check(send(ctx, http.MethodPost, chat, "", false), 409)
	finish()
	check(send(ctx, http.MethodPost, chat, "", false), 200)
	check(send(ctx, http.MethodPost, chat, a, false), 409)

	check(send(ctx, http.MethodPut, path, b, false), 204)
	check(send(ctx, http.MethodPost, chat, b, false), 200)
	check(send(ctx, http.MethodPost, chat, "", false), 200)
}

func TestREQAPI009ProxyBatchLeaseExpiresAndRequiresBearer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		proxy, err := ProxyHandler("http://localhost:4600", "upstream", &ActiveCounter{})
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
