package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samber/trakt-mcp/internal/trakt"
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

// blockingStats is Trakt's /users/me/stats, held until its request is
// canceled or the test ends.
type blockingStats struct {
	started, release chan struct{}
	// markStarted closes started once, whatever the number of requests.
	markStarted func()
	// canceled receives true when the request was canceled.
	canceled chan bool
}

func newBlockingStats(t *testing.T) *blockingStats {
	t.Helper()

	b := &blockingStats{started: make(chan struct{}), release: make(chan struct{}), canceled: make(chan bool, 1)}
	b.markStarted = sync.OnceFunc(func() { close(b.started) })

	t.Cleanup(func() { close(b.release) })

	return b
}

func (b *blockingStats) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.markStarted()

	canceled := false

	select {
	case <-r.Context().Done():
		canceled = true
	case <-b.release:
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, userStatsBody)
	}

	select {
	case b.canceled <- canceled:
	default:
	}
}

// TestShutdownEndsListenStreamAtStart: a subscriptions/listen stream never
// ends on its own; the shutdown ends it at once instead of holding the drain
// until its deadline, and ends without an error. waitServed's bound, far
// below the drain deadline, catches a stream that held it.
func TestShutdownEndsListenStreamAtStart(t *testing.T) {
	t.Parallel()

	a := newTestApp(t, servedAuthConfig(t, slog.New(slog.DiscardHandler)))
	token := connectClient(t, a)

	s := startShutdownServer(t, shutdownTimeout, shutdownReserve, *a.app.Load(), a.endStreams)

	// A handler for tools/list_changed makes the client open a listen stream.
	client := mcp.NewClient(&mcp.Implementation{Name: "listen-client", Version: "1"}, &mcp.ClientOptions{
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {},
	})

	cs, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint: "http://" + s.addr + "/mcp", HTTPClient: &http.Client{Transport: bearer{token: token}}, MaxRetries: -1,
	}, nil)
	if err != nil {
		t.Fatalf("connect the listening client: %v", err)
	}

	t.Cleanup(func() { _ = cs.Close() })

	s.waitHandlers(t, 1)

	start := time.Now()

	s.stop()

	if _, err := s.waitServed(t, start, serveWait); err != nil {
		t.Errorf("serveUntilDone = %v, want nil: the listen stream held the drain", err)
	}

	if n := s.handlers.count(); n != 0 {
		t.Errorf("%d handlers still running after the shutdown", n)
	}
}

// TestShutdownCancelsInFlightToolCall: a tool call blocked on Trakt when the
// server stops keeps running until the drain deadline, is canceled then
// (its Trakt request too), and returns before the shutdown ends, so the
// store never closes under it.
func TestShutdownCancelsInFlightToolCall(t *testing.T) {
	t.Parallel()

	a := newTestApp(t, servedAuthConfig(t, slog.New(slog.DiscardHandler)))
	token := connectClient(t, a)

	stats := newBlockingStats(t)
	a.outer.Handle("GET "+fakeTraktPrefix+"/users/me/stats", stats)

	s := startShutdownServer(t, testStopTimeout, testStopReserve, *a.app.Load(), a.endStreams)

	go func() { _ = callToolAt(t, "http://"+s.addr+"/mcp", token, toolUserStats) }()

	select {
	case <-stats.started:
	case <-time.After(serveWait):
		t.Fatal("the tool call never reached Trakt")
	}

	start := time.Now()

	s.stop()

	took, err := s.waitServed(t, start, serveWait)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("serveUntilDone = %v, want context.DeadlineExceeded", err)
	}

	if bound := testStopTimeout - testStopReserve; took < bound {
		t.Errorf("shutdown took %v: the tool call was canceled before the drain deadline %v", took, bound)
	}

	if took >= testStopTimeout {
		t.Errorf("shutdown took %v: the canceled tool call never returned", took)
	}

	if n := s.handlers.count(); n != 0 {
		t.Errorf("%d handlers still running after the shutdown", n)
	}

	select {
	case canceled := <-stats.canceled:
		if !canceled {
			t.Error("the Trakt request was answered, want it canceled")
		}
	case <-time.After(serveWait):
		t.Error("the Trakt request was never canceled")
	}
}
