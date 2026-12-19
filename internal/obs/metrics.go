// Package obs holds the Prometheus metrics of the server and the per-call
// recorder that carries the last Trakt HTTP status of a tool call to its log
// line. Metric labels never carry user or client identifiers (spec §12).
package obs

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/samber/trakt-mcp/internal/mcpauth"
)

const (
	// namespace prefixes every metric name, so they group under one prefix
	// in a shared Prometheus.
	namespace = "trakt_mcp"

	// Label names; spec §12 forbids any user or client label.
	labelTool     = "tool"
	labelStatus   = "status"
	labelEndpoint = "endpoint"
	labelCode     = "code"
	labelKind     = "kind"
	labelResult   = "result"
	labelReason   = "reason"

	// endpointOther groups every path outside knownEndpoints, so an
	// unexpected path can never add a label value per id.
	endpointOther = "other"

	// StreamServerCap is the reason of a listen stream refused because the
	// server-wide cap was reached.
	StreamServerCap = "server_cap"
	// StreamUserCap is the reason of a listen stream refused because the
	// account already holds its maximum.
	StreamUserCap = "user_cap"
)

// knownEndpoints are the first path segments of the Trakt API this server
// calls. The endpoint label takes one of them or endpointOther: ids live in
// later segments, so the label set stays bounded.
var knownEndpoints = map[string]bool{
	"checkin":         true,
	"comments":        true,
	"movies":          true,
	"oauth":           true,
	"people":          true,
	"recommendations": true,
	"search":          true,
	"shows":           true,
	"smart-lists":     true,
	"sync":            true,
	"users":           true,
}

// Values of the result label of health_checks_total: the database probe's
// state (ok, locked, timeout, error) or unauthorized for a request without the
// health credentials. The web package owns the strings; the command's tests
// keep them equal to this list.
const (
	HealthOK           = "ok"
	HealthLocked       = "locked"
	HealthTimeout      = "timeout"
	HealthError        = "error"
	HealthUnauthorized = "unauthorized"
)

// HealthResults lists the values of the result label of health_checks_total.
var HealthResults = []string{HealthOK, HealthLocked, HealthTimeout, HealthError, HealthUnauthorized}

// Metrics records tool calls, Trakt API calls, rate-limit rejections and
// OAuth grants. Every method is a no-op on a nil *Metrics, so metrics stay
// optional for callers.
type Metrics struct {
	toolCalls     *prometheus.CounterVec
	toolDuration  *prometheus.HistogramVec
	traktCalls    *prometheus.CounterVec
	traktDuration *prometheus.HistogramVec
	rateLimited   *prometheus.CounterVec
	grants        *prometheus.CounterVec

	inFlight        prometheus.Gauge
	inFlightMax     prometheus.Gauge
	inFlightRefused prometheus.Counter
	healthChecks    *prometheus.CounterVec

	batchRefused   prometheus.Counter
	streams        prometheus.Gauge
	streamsRefused *prometheus.CounterVec
	streamsExpired prometheus.Counter

	// stats are the gauges the census job refreshes from the database.
	stats *stats

	clientAuth       *prometheus.CounterVec
	keySetFetches    *prometheus.CounterVec
	documentsRefused *prometheus.CounterVec
}

// NewMetrics creates the metrics and registers them on reg. It panics when a
// metric is already registered on reg, which only a wiring bug can cause.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		stats: newStats(),
		toolCalls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "tool_calls_total",
			Help:      "MCP tool calls by tool and status (ok, error, rate_limited, canceled, invalid_input).",
		}, []string{labelTool, labelStatus}),
		toolDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace,
			Name:      "tool_call_duration_seconds",
			Help:      "MCP tool call latency by tool.",
			// Default buckets (5 ms to 10 s) cover one to a few Trakt round
			// trips, auto-paginated lists included.
			Buckets: prometheus.DefBuckets,
		}, []string{labelTool}),
		traktCalls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "trakt_calls_total",
			Help:      "Trakt API requests by endpoint group and HTTP status code (0 when no response was received).",
		}, []string{labelEndpoint, labelCode}),
		traktDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace,
			Name:      "trakt_call_duration_seconds",
			Help:      "Trakt API request latency by endpoint group.",
			// Default buckets (5 ms to 10 s) match single Trakt round trips.
			Buckets: prometheus.DefBuckets,
		}, []string{labelEndpoint}),
		rateLimited: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "rate_limited_total",
			Help:      "Tool calls refused by a rate limit, by kind (read, write, global, trakt).",
		}, []string{labelKind}),
		inFlight: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: namespace,
			Name:      "requests_in_flight",
			Help:      "MCP requests running now, capped by --max-in-flight-requests.",
		}),
		inFlightMax: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: namespace,
			Name:      "requests_in_flight_max",
			Help:      "Most MCP requests served at once (--max-in-flight-requests).",
		}),
		healthChecks: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "health_checks_total",
			Help:      "Requests to the health endpoint, by result (ok, locked, timeout, error, unauthorized).",
		}, []string{labelResult}),
		inFlightRefused: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "requests_refused_total",
			Help:      "MCP requests answered 503 because --max-in-flight-requests were already running.",
		}),
		grants: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "oauth_grants_total",
			Help:      "Access tokens issued to MCP clients, by grant type.",
		}, []string{labelKind}),
		clientAuth: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "oauth_client_auth_total",
			Help:      "Client authentications at the token and revocation endpoints, by result.",
		}, []string{labelResult}),
		keySetFetches: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "oauth_key_set_fetches_total",
			Help:      "Fetches of private_key_jwt clients' key sets (jwks_uri), by result.",
		}, []string{labelResult}),
		batchRefused: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "batch_requests_refused_total",
			Help:      "MCP requests answered 400 because their body was a JSON-RPC batch.",
		}),
		streams: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: namespace,
			Name:      "streams_in_flight",
			Help:      "subscriptions/listen streams open now, capped by --max-in-flight-streams.",
		}),
		streamsRefused: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "streams_refused_total",
			Help:      "subscriptions/listen streams refused, by reason (server_cap, user_cap).",
		}, []string{labelReason}),
		streamsExpired: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "streams_expired_total",
			Help:      "subscriptions/listen streams ended by --max-stream-lifetime.",
		}),
		documentsRefused: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "oauth_documents_refused_total",
			Help:      "Client ID Metadata Documents refused, by reason.",
		}, []string{labelReason}),
	}
	reg.MustRegister(m.toolCalls, m.toolDuration, m.traktCalls, m.traktDuration, m.rateLimited,
		m.grants, m.inFlight, m.inFlightMax, m.inFlightRefused, m.healthChecks, m.clientAuth, m.keySetFetches, m.documentsRefused,
		m.batchRefused, m.streams, m.streamsRefused, m.streamsExpired)
	reg.MustRegister(m.stats.collectors()...)

	return m
}

// ToolCall records one finished tool call.
func (m *Metrics) ToolCall(tool, status string, d time.Duration) {
	if m == nil {
		return
	}

	m.toolCalls.WithLabelValues(tool, status).Inc()
	m.toolDuration.WithLabelValues(tool).Observe(d.Seconds())
}

// TraktCall records one Trakt API request; code is 0 without a response.
func (m *Metrics) TraktCall(endpoint string, code int, d time.Duration) {
	if m == nil {
		return
	}

	m.traktCalls.WithLabelValues(endpoint, strconv.Itoa(code)).Inc()
	m.traktDuration.WithLabelValues(endpoint).Observe(d.Seconds())
}

// RateLimited records one rate-limit refusal.
func (m *Metrics) RateLimited(kind string) {
	if m == nil {
		return
	}

	m.rateLimited.WithLabelValues(kind).Inc()
}

// RequestStarted records one MCP request starting.
func (m *Metrics) RequestStarted() {
	if m == nil {
		return
	}

	m.inFlight.Inc()
}

// RequestFinished records one admitted MCP request ending.
func (m *Metrics) RequestFinished() {
	if m == nil {
		return
	}

	m.inFlight.Dec()
}

// SetMaxInFlight records the configured in-flight cap, so a dashboard can
// show saturation as requests_in_flight / requests_in_flight_max.
func (m *Metrics) SetMaxInFlight(limit int) {
	if m == nil {
		return
	}

	m.inFlightMax.Set(float64(limit))
}

// RequestRefused records one MCP request refused by the in-flight cap.
func (m *Metrics) RequestRefused() {
	if m == nil {
		return
	}

	m.inFlightRefused.Inc()
}

// HealthCheck records one request to the health endpoint, by result.
func (m *Metrics) HealthCheck(result string) {
	if m == nil {
		return
	}

	m.healthChecks.WithLabelValues(result).Inc()
}

// Grant records one access token issued with the given grant type.
func (m *Metrics) Grant(kind string) {
	if m == nil {
		return
	}

	m.grants.WithLabelValues(kind).Inc()
}

// Auth returns the recorder the authorization server reports to,
// mapped onto these metrics. On a nil *Metrics it records nothing.
func (m *Metrics) Auth() mcpauth.Metrics { return authMetrics{m: m} }

// authMetrics is the mcpauth.Metrics view of Metrics. The label values are
// the package's own fixed sets.
type authMetrics struct{ m *Metrics }

var _ mcpauth.Metrics = authMetrics{}

// ClientAuth implements mcpauth.Metrics.
func (a authMetrics) ClientAuth(result string) {
	if a.m == nil {
		return
	}

	a.m.clientAuth.WithLabelValues(result).Inc()
}

// KeySetFetch implements mcpauth.Metrics.
func (a authMetrics) KeySetFetch(result string) {
	if a.m == nil {
		return
	}

	a.m.keySetFetches.WithLabelValues(result).Inc()
}

// DocumentRefused implements mcpauth.Metrics.
func (a authMetrics) DocumentRefused(reason string) {
	if a.m == nil {
		return
	}

	a.m.documentsRefused.WithLabelValues(reason).Inc()
}

// Grant implements mcpauth.Metrics; kind is mcpauth.GrantAuthorizationCode
// or mcpauth.GrantRefreshToken. It counts on the same series as Metrics.Grant.
func (a authMetrics) Grant(kind string) { a.m.Grant(kind) }

// Transport wraps base (http.DefaultTransport when nil) so every Trakt round
// trip is counted by endpoint group and status, and its status is recorded
// for the enclosing tool call's log line. It works on a nil *Metrics too, so
// the log line keeps its Trakt status without metrics. Retries made by the
// Trakt client are separate round trips: the last one's status wins.
func (m *Metrics) Transport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}

	return &recordingTransport{base: base, metrics: m}
}

type recordingTransport struct {
	base    http.RoundTripper
	metrics *Metrics
}

// RoundTrip implements http.RoundTripper.
func (t *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	start := time.Now()
	resp, err := t.base.RoundTrip(req)

	code := 0
	if err == nil {
		code = resp.StatusCode
	}

	t.metrics.TraktCall(EndpointGroup(req.URL.Path), code, time.Since(start))
	RecordUpstreamStatus(req.Context(), code)

	return resp, err //nolint:wrapcheck // a RoundTripper must return the base error unchanged
}

// EndpointGroup is the metric label of a Trakt request path: its first
// segment when known, endpointOther otherwise.
func EndpointGroup(path string) string {
	first, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	if knownEndpoints[first] {
		return first
	}

	return endpointOther
}

// callRecorderKey keys the per-call recorder in a context.
type callRecorderKey struct{}

// callRecorder holds the HTTP status of the last Trakt request of one tool
// call. Atomic because a tool may call Trakt from several goroutines.
type callRecorder struct{ status atomic.Int64 }

// WithCallRecorder returns a context that records Trakt statuses, and a
// function reading the last recorded one (0 when Trakt was not called).
func WithCallRecorder(ctx context.Context) (context.Context, func() int) {
	rec := &callRecorder{}
	return context.WithValue(ctx, callRecorderKey{}, rec), func() int { return int(rec.status.Load()) }
}

// RecordUpstreamStatus stores code as the last Trakt status of the tool call
// in ctx; it does nothing outside a tool call.
func RecordUpstreamStatus(ctx context.Context, code int) {
	if rec, ok := ctx.Value(callRecorderKey{}).(*callRecorder); ok {
		rec.status.Store(int64(code))
	}
}

// BatchRefused records one request refused because its body was a JSON-RPC batch.
func (m *Metrics) BatchRefused() {
	if m == nil {
		return
	}

	m.batchRefused.Inc()
}

// StreamStarted records one subscriptions/listen stream admitted.
func (m *Metrics) StreamStarted() {
	if m == nil {
		return
	}

	m.streams.Inc()
}

// StreamFinished records one admitted stream ending, whatever the cause.
func (m *Metrics) StreamFinished() {
	if m == nil {
		return
	}

	m.streams.Dec()
}

// StreamRefused records one stream refused; reason is StreamServerCap or StreamUserCap.
func (m *Metrics) StreamRefused(reason string) {
	if m == nil {
		return
	}

	m.streamsRefused.WithLabelValues(reason).Inc()
}

// StreamExpired records one stream ended by the maximum stream lifetime.
func (m *Metrics) StreamExpired() {
	if m == nil {
		return
	}

	m.streamsExpired.Inc()
}
