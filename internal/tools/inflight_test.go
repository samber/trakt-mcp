package tools

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/samber/trakt-mcp/internal/obs"
)

// blockingHandler holds every request until release closes, and signals each
// arrival on entered, so a test fills the cap without sleeping.
type blockingHandler struct {
	entered chan struct{}
	release chan struct{}
}

func newBlockingHandler(capacity int) *blockingHandler {
	return &blockingHandler{
		entered: make(chan struct{}, capacity),
		release: make(chan struct{}),
	}
}

func (b *blockingHandler) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	b.entered <- struct{}{}

	<-b.release

	w.WriteHeader(http.StatusOK)
}

func serve(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
	t.Helper()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", nil))

	return rec
}

// unlabeledMetricValue returns the value of the unlabeled gauge or counter name.
func unlabeledMetricValue(t *testing.T, reg *prometheus.Registry, name string) float64 {
	t.Helper()

	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}

	for _, family := range families {
		if family.GetName() != name {
			continue
		}

		sample := family.GetMetric()[0]
		if g := sample.GetGauge(); g != nil {
			return g.GetValue()
		}

		return sample.GetCounter().GetValue()
	}

	t.Fatalf("metric %s not found", name)

	return 0
}

func TestLimitInFlight_RefusesOverCapAndReleases(t *testing.T) {
	t.Parallel()

	const maxInFlightRequests = 3

	reg := prometheus.NewRegistry()
	metrics := obs.NewMetrics(reg)
	next := newBlockingHandler(maxInFlightRequests)
	h := limitInFlight(maxInFlightRequests, metrics, next)

	var running sync.WaitGroup

	for range maxInFlightRequests {
		running.Go(func() { serve(t, h) })
	}

	for range maxInFlightRequests {
		<-next.entered
	}

	// Cap full: the next request is refused without reaching next.
	rec := serve(t, h)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status over the cap = %d, want 503", rec.Code)
	}

	if got := rec.Header().Get("Retry-After"); got != strconv.Itoa(retryAfterInFlight) {
		t.Errorf("Retry-After = %q, want %d", got, retryAfterInFlight)
	}

	if got := unlabeledMetricValue(t, reg, "trakt_mcp_requests_in_flight"); got != maxInFlightRequests {
		t.Errorf("in flight gauge = %v, want %d", got, maxInFlightRequests)
	}

	if got := unlabeledMetricValue(t, reg, "trakt_mcp_requests_refused_total"); got != 1 {
		t.Errorf("refused counter = %v, want 1", got)
	}

	// Finished requests free their slots: a new one is admitted.
	close(next.release)
	running.Wait()

	if rec := serve(t, h); rec.Code != http.StatusOK {
		t.Errorf("status after release = %d, want 200", rec.Code)
	}

	if got := unlabeledMetricValue(t, reg, "trakt_mcp_requests_in_flight"); got != 0 {
		t.Errorf("in flight gauge after release = %v, want 0", got)
	}
}

// TestLimitInFlight_AtCapBoundary pins the pivot: the request number cap is
// admitted, number cap+1 is refused.
func TestLimitInFlight_AtCapBoundary(t *testing.T) {
	t.Parallel()

	next := newBlockingHandler(1)
	h := limitInFlight(1, nil, next)

	var running sync.WaitGroup

	running.Go(func() { serve(t, h) })
	<-next.entered

	if rec := serve(t, h); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("second request status = %d, want 503", rec.Code)
	}

	close(next.release)
	running.Wait()
}

// TestLimitInFlight_ZeroDisablesCap: zero is the unset value, so nothing is
// refused however many requests run.
func TestLimitInFlight_ZeroDisablesCap(t *testing.T) {
	t.Parallel()

	const requests = 5

	next := newBlockingHandler(requests)
	h := limitInFlight(0, nil, next)

	var running sync.WaitGroup

	for range requests {
		running.Go(func() { serve(t, h) })
	}

	for range requests {
		<-next.entered
	}

	close(next.release)
	running.Wait()
}

// TestLimitInFlight_NilMetrics: a nil *obs.Metrics records nothing and must
// not panic on the refusal path.
func TestLimitInFlight_NilMetrics(t *testing.T) {
	t.Parallel()

	next := newBlockingHandler(1)
	h := limitInFlight(1, nil, next)

	var running sync.WaitGroup

	running.Go(func() { serve(t, h) })
	<-next.entered

	_ = serve(t, h)

	close(next.release)
	running.Wait()
}
