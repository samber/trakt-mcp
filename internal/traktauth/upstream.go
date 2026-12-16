// Package traktauth is the Trakt sign-in of the shared authorization server
// (internal/mcpauth). Start sends the browser to Trakt's consent page with
// PKCE; Finish exchanges Trakt's code, reads the account's profile, stores
// the user and their encrypted Trakt tokens, and returns the user id the
// server's tokens then carry.
package traktauth

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"time"

	"github.com/samber/trakt-mcp/internal/mcpauth"
	"github.com/samber/trakt-mcp/internal/store"
	"github.com/samber/trakt-mcp/internal/trakt"
)

const (
	// paramCode is the callback parameter carrying Trakt's authorization code.
	paramCode = "code"

	// pageError is the adapter's page in the shared layout (templates/).
	pageError = "trakt_error.html"
	// templatesDir holds the adapter's pages, one *.html file each.
	templatesDir = "templates"

	// revokeTimeout bounds the revoke of the grant a failed sign-in leaves at
	// Trakt: the browser waits for it before its error page shows.
	revokeTimeout = 10 * time.Second

	// Log attribute keys; Trakt errors use trakt.ErrorAttr's own.
	logKeyError  = "error"
	logKeyKind   = "kind"
	logKeyUserID = "user_id"
)

//go:embed templates/*.html
var templatesFS embed.FS

// PageTemplates returns the adapter's pages for mcpauth.Config.PageTemplates.
func PageTemplates() fs.FS {
	sub, err := fs.Sub(templatesFS, templatesDir)
	if err != nil {
		// The directory is embedded at build time; an error is a build defect.
		panic(fmt.Sprintf("traktauth: templates: %v", err))
	}

	return sub
}

// Pages renders the adapter's pages in the shared layout; *mcpauth.Server
// implements it.
type Pages interface {
	RenderPage(w http.ResponseWriter, r *http.Request, status int, name string, data any)
}

// retryLabel names the button of a refusal the user can fix by authorizing again.
const retryLabel = "Authorize on Trakt again"

// page is a refusal shown in the user's browser; Title and Message are what
// trakt_error.html reads. Message is template.HTML so a page can bold a word
// with <strong>: every message is a constant written here, never built from
// request or Trakt data.
type page struct {
	status  int
	Title   string
	Message template.HTML
	// RetryURL, when set, adds a button that replays the client's authorization
	// request, so the user lands on Trakt's authorization page again.
	RetryURL string
	// RetryLabel is the button's text; read only when RetryURL is set.
	RetryLabel string
}

var (
	pageTraktFailed = &page{
		status: http.StatusBadGateway, Title: "Trakt sign-in failed",
		Message: "Trakt did not complete the sign-in. Start again from your assistant.",
	}
	// pageMissingRights is a template: missingRightsPage copies it and sets the
	// retry URL of the sign-in it refuses.
	pageMissingRights = &page{
		status: http.StatusForbidden, Title: "Permissions missing on Trakt",
		Message: "Trakt did not grant the access this connection needs: " +
			"<strong>access to your Trakt account</strong>. Nothing was connected. " +
			"Authorize again and accept the access on Trakt's page. " +
			"If it keeps failing, the server operator must check its Trakt application.",
		RetryLabel: retryLabel,
	}
	pageInternal = &page{
		status: http.StatusInternalServerError, Title: "Something went wrong",
		Message: "The server could not complete the sign-in. Start again from your assistant.",
	}
)

// errRefused ends a sign-in the adapter refused; its page says why.
var errRefused = errors.New("traktauth: sign-in refused")

// Upstream signs users in with Trakt; it implements mcpauth.Upstream.
type Upstream struct {
	trakt *trakt.Upstream
	st    *store.Store
	log   *slog.Logger
	// pages renders refusals; nil writes nothing and leaves the server's
	// generic page.
	pages Pages
}

var _ mcpauth.Upstream = (*Upstream)(nil)

// New returns the Trakt sign-in; a nil log selects slog.Default. Call
// UsePages once the server exists.
func New(st *store.Store, up *trakt.Upstream, log *slog.Logger) *Upstream {
	if log == nil {
		log = slog.Default()
	}

	return &Upstream{trakt: up, st: st, log: log}
}

// UsePages sets the renderer of the adapter's pages, the server built with
// PageTemplates. Call it before serving.
func (u *Upstream) UsePages(p Pages) { u.pages = p }

// signIn is what Start keeps in the pending sign-in for Finish. The PKCE
// verifier is useless without Trakt's code, which only the user's browser
// receives, and the sign-in row lives 10 minutes at most.
type signIn struct {
	Verifier string `json:"verifier"`
}

// Start implements mcpauth.Upstream: it sends the browser to Trakt with p.ID
// as the state and a fresh PKCE challenge.
func (u *Upstream) Start(w http.ResponseWriter, r *http.Request, p *mcpauth.Pending) error {
	verifier, err := trakt.NewCodeVerifier()
	if err != nil {
		return fmt.Errorf("traktauth: %w", err)
	}

	data, err := json.Marshal(signIn{Verifier: verifier})
	if err != nil {
		return fmt.Errorf("traktauth: encode sign-in: %w", err)
	}

	p.SetAppData(data)
	http.Redirect(w, r, u.trakt.AuthCodeURL(p.ID, verifier), http.StatusSeeOther)

	return nil
}

// Finish implements mcpauth.Upstream: it ends Trakt's sign-in and stores the
// user and their Trakt grant. A refused sign-in gets the adapter's page and
// stores no Trakt token. One refused after the code exchange also revokes the
// grant the exchange created, so it does not stay live at Trakt.
func (u *Upstream) Finish(w http.ResponseWriter, r *http.Request, p *mcpauth.Pending) (mcpauth.FinishResult, error) {
	ctx := r.Context()

	var s signIn
	if err := json.Unmarshal(p.AppData(), &s); err != nil || s.Verifier == "" {
		u.log.ErrorContext(ctx, "traktauth: sign-in data missing", slog.String(logKeyKind, p.Kind))
		return u.refuse(w, r, pageInternal)
	}

	tok, err := u.trakt.Exchange(ctx, r.URL.Query().Get(paramCode), s.Verifier)
	if err != nil {
		u.log.WarnContext(ctx, "traktauth: trakt code exchange failed", trakt.ErrorAttr(err))
		return u.refuse(w, r, pageTraktFailed)
	}

	userID, pg := u.saveGrant(ctx, tok, p)
	if pg != nil {
		u.revokeGrant(ctx, tok.AccessToken)
		return u.refuse(w, r, pg)
	}

	return mcpauth.FinishResult{UserID: userID}, nil
}

// saveGrant reads the profile behind tok and stores the user and tok. It
// returns the user id, or the page of the step that failed, logged.
func (u *Upstream) saveGrant(ctx context.Context, tok store.TraktToken, p *mcpauth.Pending) (string, *page) {
	profile, err := u.trakt.Profile(ctx, tok.AccessToken)
	if err != nil {
		u.log.WarnContext(ctx, "traktauth: trakt profile lookup failed", trakt.ErrorAttr(err))
		return "", u.profileFailurePage(err, p)
	}

	user, err := u.st.UpsertUser(ctx, profile.TraktID, profile.Slug)
	if err != nil {
		u.log.ErrorContext(ctx, "traktauth: upsert user", slog.Any(logKeyError, err))
		return "", pageInternal
	}
	// A new consent always replaces the stored grant (spec §7).
	if err := u.st.SaveTraktToken(ctx, user.ID, tok); err != nil {
		u.log.ErrorContext(ctx, "traktauth: save trakt token", slog.String(logKeyUserID, user.ID), slog.Any(logKeyError, err))
		return "", pageInternal
	}

	return user.ID, nil
}

// profileFailurePage picks the page for a profile lookup that failed right
// after the code exchange. A 403 means Trakt refused the token for lack of
// access: the page says so and offers to authorize again. Any other failure
// keeps the generic page. Trakt has no per-permission scopes, so the status
// is the only signal. A Pending without an authorization request (built by
// hand) gets the page without the button.
func (u *Upstream) profileFailurePage(err error, p *mcpauth.Pending) *page {
	te, ok := errors.AsType[*trakt.Error](err)
	if !ok || te.Status != http.StatusForbidden {
		return pageTraktFailed
	}

	pg := *pageMissingRights
	pg.RetryURL = p.AuthorizeURL()

	return &pg
}

// revokeGrant revokes, at Trakt, the grant of a sign-in that failed after the
// code exchange. It runs detached from the request, so a browser that leaves
// does not cancel it, and within revokeTimeout. A failure is only logged: the
// user can still remove the application at Trakt.
func (u *Upstream) revokeGrant(ctx context.Context, accessToken string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeTimeout)
	defer cancel()

	if err := u.trakt.Revoke(ctx, accessToken); err != nil {
		u.log.WarnContext(ctx, "traktauth: trakt revoke of a failed sign-in's grant failed", trakt.ErrorAttr(err))
		return
	}

	u.log.InfoContext(ctx, "traktauth: revoked a failed sign-in's grant at trakt")
}

// refuse ends the sign-in with pg, when a renderer is set.
func (u *Upstream) refuse(w http.ResponseWriter, r *http.Request, pg *page) (mcpauth.FinishResult, error) {
	if u.pages != nil {
		u.pages.RenderPage(w, r, pg.status, pageError, pg)
	}

	return mcpauth.FinishResult{}, fmt.Errorf("%w: %s", errRefused, pg.Title)
}
