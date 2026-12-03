package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/samber/trakt-mcp/internal/brand"
	"github.com/samber/trakt-mcp/internal/config"
	"github.com/samber/trakt-mcp/internal/crypto"
	"github.com/samber/trakt-mcp/internal/jobs"
	"github.com/samber/trakt-mcp/internal/limits"
	"github.com/samber/trakt-mcp/internal/mcpauth"
	"github.com/samber/trakt-mcp/internal/obs"
	"github.com/samber/trakt-mcp/internal/store"
	"github.com/samber/trakt-mcp/internal/tools"
	"github.com/samber/trakt-mcp/internal/trakt"
	"github.com/samber/trakt-mcp/internal/traktauth"
	"github.com/samber/trakt-mcp/internal/web"
)

const (
	// traktCallbackPath is the Trakt redirect URI path registered on the
	// Trakt application; the authorization server serves it as its upstream
	// callback.
	traktCallbackPath = "/oauth/trakt/callback"
	// authScope is the only scope the authorization server grants.
	authScope = "trakt"
	// authScopeSentence completes the consent page's "It will be able to ...".
	authScopeSentence = "read and change your Trakt account: history, watchlist, collection, ratings, lists and check-ins"
	// authNextStep tells the user, under the consent buttons, what follows Allow.
	authNextStep = "Next, Trakt asks you to sign in and to approve this server."
	// refreshTokenTTL is how long an unused refresh token lives (spec §6.4);
	// the 180-day inactivity purge of internal/jobs matches it.
	refreshTokenTTL = 180 * 24 * time.Hour
	// authSecretLabel is the HKDF label deriving the authorization server's
	// secrets (token signatures) from the encryption keys.
	authSecretLabel = "mcpauth-secret" //nolint:gosec // G101: an HKDF label, not a credential
	// readHeaderTimeout bounds slow-header (Slowloris) clients.
	readHeaderTimeout = 10 * time.Second
	// readTimeout bounds reading a whole request, body included, so a client
	// trickling a body cannot hold a connection; every request body here
	// (MCP JSON-RPC, OAuth forms) is a few KiB and arrives in well under a second.
	readTimeout = 30 * time.Second
	// idleTimeout closes idle keep-alive connections that PaaS routers leave open.
	idleTimeout = 120 * time.Second
	// shutdownTimeout bounds the whole shutdown, from SIGINT or SIGTERM to the
	// store close; the host's kill grace period must exceed it
	// (docs/self-hosting.md).
	shutdownTimeout = time.Minute
	// drainTimeout is the part of shutdownTimeout that requests in flight get
	// to finish. The rest, trakt.RefreshTimeout, lets a token refresh that a
	// request started just before the drain deadline save its rotated token
	// before the store closes.
	drainTimeout = shutdownTimeout - trakt.RefreshTimeout
)

// runServe runs the HTTP server until ctx is done, then shuts down within
// shutdownTimeout: it drains requests, stops the background jobs, waits for
// token refreshes and closes the store. Logs go to stdout as JSON.
func runServe(ctx context.Context, cfg config.Config, stdout io.Writer) (err error) {
	log := slog.New(slog.NewJSONHandler(stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(log)

	if cfg.LogLevel <= slog.LevelDebug {
		log.WarnContext(ctx, "debug log level writes personal data (tool arguments and results) to logs")
	}

	kr, err := crypto.ParseKeyring(cfg.EncryptionKeys)
	if err != nil {
		return err
	}

	st, err := store.Open(ctx, cfg.DBPath, kr)
	if err != nil {
		return err
	}
	// Deferred first, so it runs last: after the servers and jobs stopped.
	defer func() { err = errors.Join(err, st.Close()) }()

	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	metrics := obs.NewMetrics(reg)

	var metricsHandler http.Handler
	if cfg.Metrics {
		metricsHandler = promhttp.HandlerFor(reg, promhttp.HandlerOpts{})
	}

	authStore := st.AuthStore(time.Now)

	a, err := newApp(appDeps{
		cfg:            cfg,
		auth:           authConfig(cfg, kr, log, metrics),
		st:             st,
		authStore:      authStore,
		trakt:          trakt.UpstreamConfig{ClientID: cfg.TraktClientID, ClientSecret: cfg.TraktClientSecret},
		log:            log,
		metrics:        metrics,
		metricsHandler: metricsHandler,
	})
	if err != nil {
		return err
	}

	// Request contexts outlive ctx: requests in flight at the signal finish
	// during the drain, and stopRequests cancels only those still running at
	// its deadline.
	reqCtx, stopRequests := context.WithCancel(context.WithoutCancel(ctx))
	defer stopRequests()

	servers := []*http.Server{newHTTPServer(reqCtx, cfg.Listen, a.handler, log)}
	if cfg.Metrics && cfg.MetricsListen != "" {
		servers = append(servers, newHTTPServer(reqCtx, cfg.MetricsListen, web.NewMetricsHandler(cfg, metricsHandler), log))
	}

	listeners, err := listenAll(ctx, servers)
	if err != nil {
		return err
	}

	// The jobs stop at the signal, or at a serve failure, and end beside the
	// drain: no new cleanup or purge starts while the server shuts down.
	bgCtx, stopBackground := context.WithCancel(ctx)
	defer stopBackground()

	var bg sync.WaitGroup
	bg.Go(func() { a.limiter.Run(bgCtx) })
	bg.Go(func() { jobs.Run(bgCtx, st, authStore, a.trakt, time.Now) })

	runErr := serve(ctx, log, servers, listeners)

	start := time.Now()
	deadline := start.Add(shutdownTimeout)
	runErr = errors.Join(runErr, drain(ctx, log, servers, a.endStreams, stopRequests, start.Add(drainTimeout)))

	stopBackground()

	if !waitUntil(deadline, bg.Wait) {
		log.ErrorContext(ctx, "background jobs still running at the shutdown deadline; closing the store anyway")
	}

	// Jobs and canceled requests may still run a detached refresh whose
	// rotated token must be saved before the deferred st.Close.
	waitRefreshes(ctx, log, a.trakt, deadline)

	return runErr
}

// authConfig is the authorization server's configuration for cfg: trakt-mcp's
// scope, consent lines, refresh lifetime and branding, and its Trakt callback.
func authConfig(cfg config.Config, kr *crypto.Keyring, log *slog.Logger, metrics *obs.Metrics) mcpauth.Config {
	siteURL := ""
	if cfg.SiteURL != nil {
		siteURL = cfg.SiteURL.String()
	}

	// The active key signs; the older keys, in keyring order, still verify the
	// tokens they signed, so a key rotation signs nobody out while the old
	// key stays listed (docs/self-hosting.md).
	secret, rotated := kr.HMACSecrets(authSecretLabel)

	return mcpauth.Config{
		Issuer:         strings.TrimSuffix(cfg.BaseURL.String(), "/"),
		Scope:          authScope,
		ScopeSentence:  authScopeSentence,
		NextStep:       authNextStep,
		RefreshTTL:     refreshTokenTTL,
		EnableDCR:      cfg.EnableDCR,
		CallbackPath:   traktCallbackPath,
		Branding:       brand.Branding(siteURL),
		Secret:         secret,
		RotatedSecrets: rotated,
		Logger:         log,
		Metrics:        metrics.Auth(),
	}
}

// appDeps is what newApp wires together. auth is complete (issuer, callback,
// secret...); trakt names the Trakt client and its endpoints. newApp sets 4
// of trakt's fields itself: RedirectURL (auth's issuer and callback path),
// UserAgent, HTTP (the metrics transport) and Logger (log).
type appDeps struct {
	cfg       config.Config
	auth      mcpauth.Config
	st        *store.Store
	authStore *mcpauth.Store
	trakt     trakt.UpstreamConfig
	log       *slog.Logger
	metrics   *obs.Metrics
	// metricsHandler serves Prometheus on the main listener; nil (nullable)
	// when metrics are off.
	metricsHandler http.Handler
}

// app is the main listener's handler and the parts runServe drives beside it.
type app struct {
	handler http.Handler
	trakt   *trakt.Upstream
	limiter *limits.Limiter
	// endStreams ends the long-lived MCP streams; drain calls it when
	// shutdown starts. Safe to call more than once.
	endStreams func()
}

// newApp builds the HTTP surface: the authorization server with its Trakt
// sign-in, and the MCP endpoint behind its bearer check.
func newApp(d appDeps) (*app, error) {
	tcfg := d.trakt
	tcfg.RedirectURL = d.auth.Issuer + d.auth.CallbackPath
	tcfg.UserAgent = userAgent()
	// Always wired, metrics or not: the transport also records the Trakt
	// status that tool-call log lines report.
	tcfg.HTTP = &http.Client{Transport: d.metrics.Transport(nil)}
	tcfg.Logger = d.log
	up := trakt.NewUpstream(tcfg, d.st)

	signIn := traktauth.New(d.st, up, d.log)

	acfg := d.auth
	if acfg.PageTemplates == nil {
		acfg.PageTemplates = traktauth.PageTemplates()
	}

	authSrv, err := mcpauth.New(acfg, d.authStore, signIn)
	if err != nil {
		return nil, err
	}

	signIn.UsePages(authSrv)

	lim := limits.New(d.cfg.RateLimitReads, d.cfg.RateLimitWrites, limits.WithGlobal(d.cfg.RateLimitGlobal))
	draining := make(chan struct{})
	mcpHandler := tools.NewHandler(tools.Deps{
		Trakt:               up,
		Store:               d.st,
		Limiter:             lim,
		Verifier:            authSrv.Verifier(),
		ResourceMetadataURL: authSrv.ResourceMetadataURL(),
		Version:             appVersion(),
		Logger:              d.log,
		Metrics:             d.metrics,
		Draining:            draining,
	})

	return &app{
		handler:    web.New(d.cfg, authSrv, mcpHandler, d.metricsHandler),
		trakt:      up,
		limiter:    lim,
		endStreams: sync.OnceFunc(func() { close(draining) }),
	}, nil
}

// refreshWaiter is the part of trakt.Upstream that shutdown waits on.
type refreshWaiter interface {
	Wait(ctx context.Context) error
}

// waitRefreshes waits until deadline for running token refreshes. ctx is
// usually canceled already, so the wait gets its own deadline. A timeout is
// logged, not returned: the store closes anyway, and the affected user will
// have to reconnect.
func waitRefreshes(ctx context.Context, log *slog.Logger, w refreshWaiter, deadline time.Time) {
	waitCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	defer cancel()

	if err := w.Wait(waitCtx); err != nil {
		log.ErrorContext(ctx, "token refresh still running at shutdown; its rotated token may be lost",
			slog.String("error", err.Error()))
	}
}

// listenAll binds every server's address before anything starts serving, so a
// taken port fails the command at once. On failure it closes the listeners
// already bound.
func listenAll(ctx context.Context, servers []*http.Server) ([]net.Listener, error) {
	listeners := make([]net.Listener, 0, len(servers))

	for _, srv := range servers {
		ln, err := new(net.ListenConfig).Listen(ctx, "tcp", srv.Addr)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("listen %s: %w", srv.Addr, err), closeAll(listeners))
		}

		listeners = append(listeners, ln)
	}

	return listeners, nil
}

// waitUntil runs wait and reports whether it returned by deadline. Past the
// deadline it returns false and leaves wait running.
func waitUntil(deadline time.Time, wait func()) bool {
	done := make(chan struct{})

	go func() {
		wait()
		close(done)
	}()

	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()

	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// serve serves every listener until ctx is done or one server fails, and
// returns that failure. The servers keep running: drain stops them.
func serve(ctx context.Context, log *slog.Logger, servers []*http.Server, listeners []net.Listener) error {
	serveErr := make(chan error, len(servers))

	for i, srv := range servers {
		log.InfoContext(ctx, "listening", slog.String("addr", listeners[i].Addr().String()))
		go func() {
			if err := srv.Serve(listeners[i]); !errors.Is(err, http.ErrServerClosed) {
				serveErr <- fmt.Errorf("serve %s: %w", srv.Addr, err)
			}
		}()
	}

	select {
	case <-ctx.Done():
		log.InfoContext(ctx, "shutting down")
		return nil
	case err := <-serveErr:
		return err
	}
}

// drain stops every server by deadline. It first calls endStreams: a
// long-lived MCP stream never ends on its own and would hold the drain until
// the deadline. Shutdown then closes the listeners and waits for the
// requests in flight. At the deadline, stopRequests cancels the requests
// still running and Close drops their connections. It returns every
// shutdown error; a request still running at the deadline makes it
// context.DeadlineExceeded.
func drain(ctx context.Context, log *slog.Logger, servers []*http.Server, endStreams func(), stopRequests context.CancelFunc, deadline time.Time) error {
	endStreams()

	// ctx is already done here; the drain needs its own deadline.
	drainCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	defer cancel()

	errs := make([]error, len(servers))

	var wg sync.WaitGroup
	for i, srv := range servers {
		wg.Go(func() {
			if err := srv.Shutdown(drainCtx); err != nil {
				errs[i] = fmt.Errorf("shutdown %s: %w", srv.Addr, err)
			}
		})
	}

	wg.Wait()

	if drainCtx.Err() == nil {
		return errors.Join(errs...)
	}

	log.WarnContext(ctx, "requests still running at the drain deadline; canceling them")
	stopRequests()

	for _, srv := range servers {
		if err := srv.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close %s: %w", srv.Addr, err))
		}
	}

	return errors.Join(errs...)
}

// newHTTPServer returns a server whose request contexts derive from base.
func newHTTPServer(base context.Context, addr string, h http.Handler, log *slog.Logger) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		BaseContext:       func(net.Listener) context.Context { return base },
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
}

func closeAll(listeners []net.Listener) error {
	var errs []error
	for _, ln := range listeners {
		errs = append(errs, ln.Close())
	}

	return errors.Join(errs...)
}
