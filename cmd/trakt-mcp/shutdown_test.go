package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samber/trakt-mcp/internal/trakt"
)

const (
	// testDrainBound is the injected drain bound of the slow and stuck
	// request tests: short, so the stuck test ends quickly.
	testDrainBound = 500 * time.Millisecond
	// testSlowRequest is how long the slow handler works: well inside testDrainBound.
	testSlowRequest = 100 * time.Millisecond
	// testListenBound is the drain bound of the listen stream test: a
	// listen stream that held the drain would end it with this error.
	testListenBound = 5 * time.Second
	// slowBody is what the slow handler answers once its work is done.
	slowBody = "done"
)

// fakeWaiter records the deadline it was given and answers with err.
type fakeWaiter struct {
	deadline time.Time
	hasDL    bool
	canceled bool
	err      error
}

func (f *fakeWaiter) Wait(ctx context.Context) error {
	f.deadline, f.hasDL = ctx.Deadline()
	f.canceled = ctx.Err() != nil

	return f.err
}

// TestShutdownBounds pins the whole shutdown to one minute, and the drain to
// a part of it that leaves a whole token refresh after the drain deadline.
func TestShutdownBounds(t *testing.T) {
	t.Parallel()

	if shutdownTimeout != time.Minute {
		t.Errorf("shutdownTimeout = %v, want 1m", shutdownTimeout)
	}

	if drainTimeout <= 0 || shutdownTimeout-drainTimeout < trakt.RefreshTimeout {
		t.Errorf("drainTimeout = %v: want positive, with at least trakt.RefreshTimeout (%v) left of shutdownTimeout",
			drainTimeout, trakt.RefreshTimeout)
	}
}

func TestWaitRefreshes_WaitsUntilShutdownDeadline(t *testing.T) {
	t.Parallel()

	// The serve ctx is already canceled at shutdown; the wait must not inherit that.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	w := &fakeWaiter{}
	deadline := time.Now().Add(trakt.RefreshTimeout)

	waitRefreshes(ctx, slog.New(slog.DiscardHandler), w, deadline)

	if !w.hasDL || !w.deadline.Equal(deadline) {
		t.Errorf("Wait deadline = %v (set %t), want %v", w.deadline, w.hasDL, deadline)
	}

	if w.canceled {
		t.Error("Wait got an already canceled ctx")
	}
}

func TestWaitRefreshes_LogsTimeout(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	w := &fakeWaiter{err: context.DeadlineExceeded}
	waitRefreshes(context.Background(), slog.New(slog.NewTextHandler(&buf, nil)), w, time.Now().Add(time.Second))

	if !strings.Contains(buf.String(), "level=ERROR") {
		t.Error("a Wait timeout was not logged")
	}
}

func TestWaitUntil(t *testing.T) {
	t.Parallel()

	if !waitUntil(time.Now().Add(serveWait), func() {}) {
		t.Error("waitUntil = false for a wait that ended at once")
	}

	stuck := make(chan struct{})

	t.Cleanup(func() { close(stuck) })

	start := time.Now()
	if waitUntil(start.Add(testSlowRequest), func() { <-stuck }) {
		t.Error("waitUntil = true for a wait still running")
	}

	if elapsed := time.Since(start); elapsed > serveWait {
		t.Errorf("waitUntil returned after %v, want about %v", elapsed, testSlowRequest)
	}
}

// drainTestServer serves h on a loopback port with request contexts derived
// from a base context that the returned func cancels, as runServe does.
func drainTestServer(t *testing.T, h http.Handler) (*http.Server, string, context.CancelFunc) {
	t.Helper()

	reqCtx, stopRequests := context.WithCancel(context.Background())
	t.Cleanup(stopRequests)

	srv := newHTTPServer(reqCtx, "127.0.0.1:0", h, slog.New(slog.DiscardHandler))

	ln, err := new(net.ListenConfig).Listen(t.Context(), "tcp", srv.Addr)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	go func() { _ = srv.Serve(ln) }()

	t.Cleanup(func() { _ = srv.Close() })

	return srv, "http://" + ln.Addr().String(), stopRequests
}

// getAsync sends GET url in the background and delivers the body, or the error.
func getAsync(t *testing.T, url string) <-chan string {
	t.Helper()

	got := make(chan string, 1)

	go func() {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
		if err != nil {
			got <- err.Error()
			return
		}

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			got <- err.Error()
			return
		}

		defer func() { _ = resp.Body.Close() }()

		body, err := io.ReadAll(resp.Body)
		if err != nil {
			got <- err.Error()
			return
		}

		got <- string(body)
	}()

	return got
}

// TestDrain_SlowRequestFinishes: a request that ends before the drain bound
// completes normally, its context never canceled, and the drain reports nothing.
func TestDrain_SlowRequestFinishes(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	canceled := make(chan bool, 1)

	srv, base, stop := drainTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		time.Sleep(testSlowRequest)

		canceled <- r.Context().Err() != nil

		_, _ = io.WriteString(w, slowBody)
	}))

	body := getAsync(t, base)

	<-started

	err := drain(context.Background(), slog.New(slog.DiscardHandler), []*http.Server{srv}, func() {}, stop, time.Now().Add(testDrainBound))
	if err != nil {
		t.Errorf("drain: %v, want nil", err)
	}

	if <-canceled {
		t.Error("the slow request's context was canceled before it finished")
	}

	if got := <-body; got != slowBody {
		t.Errorf("response = %q, want %q", got, slowBody)
	}
}

// TestDrain_StuckRequestCanceledAtDeadline: a request still running at the
// drain bound sees its context canceled, and the drain returns at the bound
// with the deadline error.
func TestDrain_StuckRequestCanceledAtDeadline(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	ended := make(chan error, 1)

	srv, base, stop := drainTestServer(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()

		ended <- r.Context().Err()
	}))

	_ = getAsync(t, base)

	<-started

	start := time.Now()

	err := drain(context.Background(), slog.New(slog.DiscardHandler), []*http.Server{srv}, func() {}, stop, start.Add(testDrainBound))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("drain = %v, want context.DeadlineExceeded", err)
	}

	if elapsed := time.Since(start); elapsed < testDrainBound || elapsed > serveWait {
		t.Errorf("drain returned after %v, want about %v", elapsed, testDrainBound)
	}

	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("stuck request context error = %v, want context.Canceled", err)
		}
	case <-time.After(serveWait):
		t.Fatal("the stuck request was never canceled")
	}
}

// blockingStats is Trakt's /users/me/stats, held until release is closed.
type blockingStats struct {
	started, release chan struct{}
}

func (b *blockingStats) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	close(b.started)
	<-b.release

	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, userStatsBody)
}

// TestDrain_EndsListenStreamsWhileToolCallsFinish: a subscriptions/listen
// stream, which a client following tool list changes keeps open, never ends
// on its own. The drain ends it at once, while a tool call in flight runs to
// its answer, so the drain returns as soon as the call is done.
func TestDrain_EndsListenStreamsWhileToolCallsFinish(t *testing.T) {
	t.Parallel()

	a := newTestApp(t, servedAuthConfig(t, slog.New(slog.DiscardHandler)))
	token := connectClient(t, a)

	stats := &blockingStats{started: make(chan struct{}), release: make(chan struct{})}
	a.outer.Handle("GET "+fakeTraktPrefix+"/users/me/stats", stats)

	listener := mcp.NewClient(&mcp.Implementation{Name: "listen-client", Version: "1"}, &mcp.ClientOptions{
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {},
	})

	ls, err := listener.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint: a.srv.URL + "/mcp", HTTPClient: &http.Client{Transport: bearer{token: token}}, MaxRetries: -1,
	}, nil)
	if err != nil {
		t.Fatalf("connect the listening client: %v", err)
	}

	t.Cleanup(func() { _ = ls.Close() })

	called := make(chan error, 1)

	go func() { called <- callTool(t, a, token, toolUserStats) }()

	select {
	case <-stats.started:
	case <-time.After(serveWait):
		t.Fatal("the tool call never reached Trakt")
	}

	drained := make(chan error, 1)

	go func() {
		drained <- drain(context.Background(), slog.New(slog.DiscardHandler), []*http.Server{a.srv.Config},
			a.endStreams, func() {}, time.Now().Add(testListenBound))
	}()

	close(stats.release)

	if err := <-called; err != nil {
		t.Errorf("tool call during the drain: %v", err)
	}

	select {
	case err := <-drained:
		if err != nil {
			t.Errorf("drain = %v, want nil: the listen stream held it", err)
		}
	case <-time.After(serveWait):
		t.Fatal("the drain did not end")
	}
}
