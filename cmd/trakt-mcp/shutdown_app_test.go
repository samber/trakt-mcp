package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samber/trakt-mcp/internal/traktauth/trakttest"
)

const (
	// pathFakeToken is the fake Trakt's token endpoint.
	pathFakeToken = fakeTraktPrefix + "/oauth/token"
	// msgRetryLater ends the tool error a call refused during the stop gets.
	msgRetryLater = "retry later"
)

// blockingHistory is Trakt's /sync/history, held until its request is
// canceled or the test ends.
type blockingHistory struct {
	started, release chan struct{}
	// markStarted closes started once, whatever the number of requests.
	markStarted func()
	// canceled receives true when the request was canceled.
	canceled chan bool
}

func newBlockingHistory(t *testing.T) *blockingHistory {
	t.Helper()

	b := &blockingHistory{started: make(chan struct{}), release: make(chan struct{}), canceled: make(chan bool, 1)}
	b.markStarted = sync.OnceFunc(func() { close(b.started) })

	t.Cleanup(func() { close(b.release) })

	return b
}

func (b *blockingHistory) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.markStarted()

	canceled := false

	select {
	case <-r.Context().Done():
		canceled = true
	case <-b.release:
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, emptyHistoryBody)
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

	history := newBlockingHistory(t)
	a.outer.Handle("GET "+fakeTraktPrefix+"/sync/history", history)

	s := startShutdownServer(t, testStopTimeout, testStopReserve, *a.app.Load(), a.endStreams)

	go func() { _ = callToolAt(t, "http://"+s.addr+"/mcp", token, toolHistory) }()

	select {
	case <-history.started:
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
	case canceled := <-history.canceled:
		if !canceled {
			t.Error("the Trakt request was answered, want it canceled")
		}
	case <-time.After(serveWait):
		t.Error("the Trakt request was never canceled")
	}
}

// TestShutdownRefusesNewTokenRefresh: once the stop started, a tool call whose
// Trakt token expired fails at once with a retry-later error and sends no
// token request, so no rotation starts that the store's close could cut.
func TestShutdownRefusesNewTokenRefresh(t *testing.T) {
	t.Parallel()

	a := newTestApp(t, servedAuthConfig(t, slog.New(slog.DiscardHandler)))
	token := connectClient(t, a)
	ctx := context.Background()

	history := &historyAPI{}
	a.outer.Handle("GET "+fakeTraktPrefix+"/sync/history", history)

	user, err := a.st.UserBySlugOrTraktID(ctx, trakttest.DefaultTraktID)
	if err != nil {
		t.Fatalf("signed-in user not stored: %v", err)
	}

	stored, err := a.st.TraktToken(ctx, user.ID)
	if err != nil {
		t.Fatalf("TraktToken: %v", err)
	}

	stored.Expiry = time.Now().Add(-time.Hour)
	if err := a.st.SaveTraktToken(ctx, user.ID, stored); err != nil {
		t.Fatalf("SaveTraktToken: %v", err)
	}

	var tokenRequests atomic.Int32

	fake := http.StripPrefix(fakeTraktPrefix, a.trakt.Handler())
	a.outer.Handle("POST "+pathFakeToken, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenRequests.Add(1)
		fake.ServeHTTP(w, r)
	}))

	a.endStreams()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)

	cs, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint: a.srv.URL + "/mcp", HTTPClient: &http.Client{Transport: bearer{token: token}},
		MaxRetries: -1, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	t.Cleanup(func() { _ = cs.Close() })

	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: toolHistory, Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("%s: %v", toolHistory, err)
	}

	if text := toolText(res); !res.IsError || !strings.Contains(text, msgRetryLater) {
		t.Errorf("%s = %q (error %t), want a %q tool error", toolHistory, text, res.IsError, msgRetryLater)
	}

	if n := tokenRequests.Load(); n != 0 {
		t.Errorf("token requests = %d, want 0", n)
	}

	if got := history.authorizations(); len(got) != 0 {
		t.Errorf("Trakt API calls = %v, want none", got)
	}
}

// toolText joins the text parts of a tool result.
func toolText(res *mcp.CallToolResult) string {
	var parts []string

	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}

	return strings.Join(parts, " ")
}
