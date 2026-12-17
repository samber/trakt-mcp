// Package jobs runs the background cleanup of spec §10: hourly removal of the
// authorization server's expired rows (tokens, sign-ins in progress, client
// assertion ids), and a daily purge of inactive users (user rows deleted
// first, then the Trakt grant revoked) and unused clients. It also flushes
// the batched last_seen_at updates every minute.
package jobs

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/samber/trakt-mcp/internal/store"
	"github.com/samber/trakt-mcp/internal/trakt"
)

const (
	// cleanupInterval is the spec's hourly sweep of expired rows (§10).
	cleanupInterval = time.Hour
	// purgeInterval is the spec's daily purge of inactive users (§10).
	purgeInterval = 24 * time.Hour
	// touchFlushInterval is how often accumulated last_seen_at updates reach the
	// database: one transaction a minute whatever the traffic. The inactivity
	// purge counts in days, so the lag is harmless.
	touchFlushInterval = time.Minute
	// inactivityWindow is the 180-day inactivity limit of spec §10; it also
	// matches the refresh token lifetime, so a purged user holds no live grant.
	inactivityWindow = 180 * 24 * time.Hour
	// neverUsedClientWindow purges clients that never obtained a token after a
	// day: anyone can create them without authenticating (DCR, CIMD lookups),
	// and a real client finishes its first sign-in within minutes.
	neverUsedClientWindow = 24 * time.Hour
	// reasonInactive is the "user disconnected" log reason of the inactivity
	// purge; the Trakt-side revocation has its own reason in package trakt.
	reasonInactive = "inactive"
)

// Revoker revokes a Trakt token; *trakt.Upstream implements it.
type Revoker interface {
	Revoke(ctx context.Context, token string) error
}

// AuthRows is the cleanup of the shared authorization server's tables;
// *mcpauth.Store implements it.
type AuthRows interface {
	DeleteExpired(ctx context.Context, now time.Time) (int, error)
	PurgeUnusedClients(ctx context.Context, usedBefore, neverUsedBefore time.Time) (int, error)
}

// Observer receives the counts the census job reads, for metrics;
// *obs.Metrics implements it.
type Observer interface {
	Census(c store.Census)
}

// noObserver drops every event.
type noObserver struct{}

func (noObserver) Census(store.Census) {}

// Option configures Run.
type Option func(*runner)

// WithObserver reports the census counts to o.
func WithObserver(o Observer) Option {
	return func(r *runner) { r.obs = o }
}

// runner carries what the options set.
type runner struct {
	obs Observer
}

// Run performs the cleanup, the purge and the census once, then every job on
// its interval, until ctx is done. The first pass runs at start so frequent
// restarts never skip the daily purge. The last_seen_at flush has no first
// pass: nothing is pending at start. The census follows each flush, so its
// active-user counts are as fresh as the database. It shares this goroutine
// with the purge, so a flush and a purge never overlap. now is the clock;
// time.Now in production.
func Run(ctx context.Context, st *store.Store, auth AuthRows, rv Revoker, now func() time.Time, opts ...Option) {
	r := &runner{obs: noObserver{}}

	for _, opt := range opts {
		opt(r)
	}

	cleanup(ctx, auth, now)
	purge(ctx, st, auth, rv, now)
	r.census(ctx, st, now)

	flush := time.NewTicker(touchFlushInterval)
	defer flush.Stop()

	hourly := time.NewTicker(cleanupInterval)
	defer hourly.Stop()

	daily := time.NewTicker(purgeInterval)
	defer daily.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-flush.C:
			flushTouches(ctx, st)
			r.census(ctx, st, now)
		case <-hourly.C:
			cleanup(ctx, auth, now)
		case <-daily.C:
			purge(ctx, st, auth, rv, now)
		}
	}
}

// flushTouches writes the pending last_seen_at updates. A failure keeps them
// pending for the next tick and for the flush in Store.Close.
func flushTouches(ctx context.Context, st *store.Store) {
	if err := st.FlushTouches(ctx); err != nil {
		logError(ctx, "jobs: flush last seen", err)
	}
}

// census reads the aggregate counts for the gauges. A failure is logged and
// the gauges keep their last values until the next tick.
func (r *runner) census(ctx context.Context, st *store.Store, now func() time.Time) {
	c, err := st.Census(ctx, now())
	if err != nil {
		logError(ctx, "jobs: census", err)
		return
	}

	r.obs.Census(c)
}

// cleanup deletes the authorization server's expired tokens, sign-ins in
// progress and client assertion ids.
func cleanup(ctx context.Context, auth AuthRows, now func() time.Time) {
	n, err := auth.DeleteExpired(ctx, now())
	if err != nil {
		logError(ctx, "jobs: delete expired rows", err)
		return
	}

	slog.DebugContext(ctx, "jobs: deleted expired rows", slog.Int("count", n))
}

// purge deletes users and clients unused for inactivityWindow.
func purge(ctx context.Context, st *store.Store, auth AuthRows, rv Revoker, now func() time.Time) {
	cutoff := now().Add(-inactivityWindow)

	users, err := st.InactiveUsers(ctx, cutoff)
	if err != nil {
		logError(ctx, "jobs: list inactive users", err)
	}

	for _, u := range users {
		if ctx.Err() != nil {
			return
		}

		purgeUser(ctx, st, rv, u.ID, cutoff)
	}

	n, err := auth.PurgeUnusedClients(ctx, cutoff, now().Add(-neverUsedClientWindow))
	if err != nil {
		logError(ctx, "jobs: purge unused clients", err)
		return
	}

	if n > 0 {
		slog.InfoContext(ctx, "jobs: purged unused clients", slog.Int("count", n))
	}
}

// purgeUser deletes an inactive user, then revokes the Trakt grant read
// just before. The delete is guarded: a user who reconnected since
// InactiveUsers ran (newer last_seen_at, or a new refresh token) is kept, and
// their grant is not revoked. Revoking after the delete means the token
// revoked is exactly the one deleted. A token that cannot be read (sealed
// under a retired key) is not revoked and does not block the purge: the local
// data must go regardless. A failed revoke only warns, for the same reason;
// the user can still revoke from their Trakt connected-apps page.
func purgeUser(ctx context.Context, st *store.Store, rv Revoker, userID string, cutoff time.Time) {
	refresh := ""
	// expected is nullable: nil deletes without comparing the stored token.
	expected := &refresh

	tok, err := st.TraktToken(ctx, userID)
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		slog.WarnContext(ctx, "jobs: read trakt token, deleting user without revoking",
			slog.String("user_id", userID), slog.Any("error", err))

		expected = nil
	default:
		refresh = tok.RefreshToken
	}

	deleted, err := st.DeleteUserIfInactive(ctx, userID, cutoff, expected)
	if err != nil {
		logError(ctx, "jobs: delete inactive user", err, slog.String("user_id", userID))
		return
	}

	if !deleted {
		slog.InfoContext(ctx, "jobs: user active again, not purged", slog.String("user_id", userID))
		return
	}

	slog.InfoContext(ctx, "user disconnected", slog.String("user_id", userID), slog.String("reason", reasonInactive))

	if refresh == "" {
		return
	}

	if err := rv.Revoke(ctx, refresh); err != nil {
		slog.WarnContext(ctx, "jobs: trakt revoke failed after deleting the user",
			slog.String("user_id", userID), trakt.ErrorAttr(err))
	}
}

// logError logs a job failure, except the expected one when shutdown
// cancels a job mid-flight.
func logError(ctx context.Context, msg string, err error, attrs ...any) {
	if ctx.Err() != nil {
		return
	}

	slog.ErrorContext(ctx, msg, append(attrs, slog.Any("error", err))...)
}
