package agent

import (
	"context"
	"crypto/subtle"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type activeRequestGeneration struct {
	mu              sync.Mutex
	value           int
	batch           *proxyBatch
	retired         bool
	completedTiming completedStrataTiming
}

type ActiveCounter struct {
	current atomic.Pointer[activeRequestGeneration]
}

func (c *ActiveCounter) generation() *activeRequestGeneration {
	if current := c.current.Load(); current != nil {
		return current
	}
	created := &activeRequestGeneration{}
	if c.current.CompareAndSwap(nil, created) {
		return created
	}
	return c.current.Load()
}

func (c *ActiveCounter) Inc() {
	g := c.generation()
	g.mu.Lock()
	g.value++
	g.mu.Unlock()
}

func (c *ActiveCounter) Dec() {
	g := c.generation()
	g.mu.Lock()
	g.value--
	g.mu.Unlock()
}

// Begin counts one request against the current runtime generation and returns
// an idempotent completion function bound to that generation. A late completion
// from an old runtime therefore cannot decrement the replacement runtime's count.
func (c *ActiveCounter) Begin() func() {
	g := c.generation()
	g.mu.Lock()
	finish := g.beginLocked()
	g.mu.Unlock()
	return finish
}

// Reset starts request accounting for a replacement runtime. Existing handlers
// retain their old generation, so their deferred completions remain isolated.
func (c *ActiveCounter) Reset() {
	if prior := c.current.Swap(&activeRequestGeneration{}); prior != nil {
		prior.mu.Lock()
		prior.retired = true
		if prior.batch != nil {
			prior.batch.cancel()
		}
		prior.mu.Unlock()
	}
}

func (c *ActiveCounter) Value() int {
	g := c.generation()
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.value
}

type RuntimeTargetProvider interface {
	TargetURL() string
}

type staticTarget string

func (s staticTarget) TargetURL() string { return string(s) }

// ProxyHandler guards the local runtime API: only /v1/chat/completions is
// forwarded, only with the upstream bearer token, and never with credential
// or batch admission headers. The private batch control is handled locally. The target may be a fixed string or a RuntimeTargetProvider; providers
// are read per request so runtime/profile switches do not rebuild the HTTP server.
func ProxyHandler(targetInput any, upstreamToken string, counters ...*ActiveCounter) (http.Handler, error) {
	provider, err := targetProvider(targetInput)
	if err != nil {
		return nil, err
	}
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/v1/chat/completions" && req.URL.Path != proxyBatchPath {
			http.NotFound(w, req)
			return
		}
		if subtle.ConstantTimeCompare([]byte(req.Header.Get("authorization")), []byte("Bearer "+upstreamToken)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var generation *activeRequestGeneration
		if len(counters) > 0 && counters[0] != nil {
			generation = counters[0].generation()
		}
		if req.URL.Path == proxyBatchPath {
			serveProxyBatch(w, req, generation, provider)
			return
		}
		batchID := req.Header.Get(proxyBatchHeader)
		var targetText string
		if generation != nil {
			finish, lease := generation.admit(batchID, time.Now())
			if finish == nil {
				http.Error(w, "node_reserved_or_batch_not_admitted", http.StatusConflict)
				return
			}
			defer finish()
			if lease != nil {
				// Parent the upstream call to the verified runtime lease so
				// revocation cancels the forwarding context synchronously.
				parent := lease.ctx
				if server := req.Context().Value(http.ServerContextKey); server != nil {
					parent = context.WithValue(parent, http.ServerContextKey, server)
				}
				ctx, cancel := context.WithCancel(parent)
				defer cancel()
				stop := context.AfterFunc(req.Context(), cancel)
				defer stop()
				if ctx.Err() != nil || req.Context().Err() != nil {
					http.Error(w, "batch_not_admitted", http.StatusConflict)
					return
				}
				response := http.NewResponseController(w)
				if err := response.SetWriteDeadline(lease.expires); err != nil {
					http.Error(w, "batch_write_deadline_unavailable", http.StatusServiceUnavailable)
					return
				}
				// net/http clears its write deadline after flushing the response.
				if ctx.Err() != nil || req.Context().Err() != nil {
					http.Error(w, "batch_not_admitted", http.StatusConflict)
					return
				}
				req = req.WithContext(ctx)
				targetText = lease.target.URL
			}
		} else if batchID != "" {
			http.Error(w, "batch_admission_unavailable", http.StatusServiceUnavailable)
			return
		}
		if batchID == "" {
			targetText = strings.TrimRight(provider.TargetURL(), "/")
		}
		if generation != nil && counters[0].generation() != generation {
			http.Error(w, "runtime_replaced", http.StatusServiceUnavailable)
			return
		}
		if targetText == "" {
			http.Error(w, "runtime_unavailable", http.StatusServiceUnavailable)
			return
		}
		target, err := url.Parse(targetText)
		if err != nil {
			http.Error(w, "runtime_unavailable", http.StatusServiceUnavailable)
			return
		}
		proxy := httputil.NewSingleHostReverseProxy(target)
		originalDirector := proxy.Director
		proxy.Director = func(req *http.Request) {
			originalDirector(req)
			req.URL.Path = singleJoiningSlash(target.Path, req.URL.Path)
			filterRuntimeHeaders(req.Header)
		}
		proxy.ServeHTTP(w, req)
	}), nil
}

func targetProvider(input any) (RuntimeTargetProvider, error) {
	switch target := input.(type) {
	case string:
		if _, err := url.Parse(strings.TrimRight(target, "/")); err != nil {
			return nil, err
		}
		return staticTarget(target), nil
	case RuntimeTargetProvider:
		return target, nil
	default:
		return nil, http.ErrAbortHandler
	}
}

func filterRuntimeHeaders(headers http.Header) {
	for name := range headers {
		lower := strings.ToLower(name)
		if lower == "authorization" || lower == "x-api-key" || lower == proxyBatchHeader || strings.HasPrefix(lower, proxyBatchHeader+"-") || strings.HasPrefix(lower, "cf-") || strings.Contains(lower, "api-token") {
			delete(headers, name)
		}
	}
}

func singleJoiningSlash(left string, right string) string {
	leftSlash := strings.HasSuffix(left, "/")
	rightSlash := strings.HasPrefix(right, "/")
	switch {
	case leftSlash && rightSlash:
		return left + right[1:]
	case !leftSlash && !rightSlash:
		return left + "/" + right
	default:
		return left + right
	}
}

const ProxyAnchors = "REQ-NODE-003 REQ-SEC-003 REQ-SEC-004"
