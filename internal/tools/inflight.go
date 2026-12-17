package tools

import (
	"net/http"
	"strconv"
	"sync/atomic"

	"github.com/samber/trakt-mcp/internal/obs"
)

const (
	// retryAfterInFlight is the delay, in seconds, a refused client is told to
	// wait: most requests finish within a second, so a short wait finds a slot.
	retryAfterInFlight = 1
	// msgInFlightFull answers a request refused by the cap.
	msgInFlightFull = "server busy, retry later"
)

// limitInFlight lets at most maxInFlightRequests requests run through next at once and
// answers the others 503 with Retry-After. The running count and the refusals
// go to metrics. A maxInFlightRequests of zero or less (nullable: unset) disables the
// cap, but the count stays recorded.
func limitInFlight(maxInFlightRequests int, metrics *obs.Metrics, next http.Handler) http.Handler {
	var running atomic.Int64

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Reserve first, then check: two simultaneous requests cannot both
		// slip under the cap.
		n := running.Add(1)
		if maxInFlightRequests > 0 && n > int64(maxInFlightRequests) {
			running.Add(-1)
			metrics.RequestRefused()

			w.Header().Set("Retry-After", strconv.Itoa(retryAfterInFlight))
			http.Error(w, msgInFlightFull, http.StatusServiceUnavailable)

			return
		}

		metrics.RequestStarted()

		defer func() {
			running.Add(-1)
			metrics.RequestFinished()
		}()

		next.ServeHTTP(w, r)
	})
}
