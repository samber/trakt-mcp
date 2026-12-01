package tools

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/samber/trakt-mcp/internal/limits"
)

const (
	toolWhatToWatch          = "what_to_watch"
	toolHideRecommendation   = "hide_recommendation"
	toolUnhideRecommendation = "unhide_recommendation"

	// Routes keep the trailing slash the generated client sends for the
	// recommendation lists.
	routeMovieRecommendations = "GET /recommendations/movies/"
	routeShowRecommendations  = "GET /recommendations/shows/"
	pathHiddenRecsRemove      = "/users/hidden/recommendations/remove"
	routeHiddenRecsRemove     = "POST " + pathHiddenRecsRemove

	argIgnoreCollected   = "ignore_collected"
	argIgnoreWatchlisted = "ignore_watchlisted"

	// queryTrue and queryFalse are booleans as they appear in a query string.
	queryTrue  = "true"
	queryFalse = "false"

	keyHidden   = "hidden"
	keyUnhidden = "unhidden"
	// testFavoritedBy is the fixture field naming other users, which the
	// recommendation tools drop.
	testFavoritedBy = "items.0.favorited_by"

	// Output sections of what_to_watch.
	sectionMovies = "movies"
	sectionShows  = "shows"
	sectionUpNext = "up_next"
	typeAll       = "all"

	fixtureMovieRecs = "recommendations_movies"
	fixtureShowRecs  = "recommendations_shows"
	fixtureUpNext    = "up_next"
)

func init() {
	accountCaseSets = append(accountCaseSets, recommendationCases)
	accountAccess[toolWhatToWatch] = Read
	accountAccess[toolHideRecommendation] = Write
	accountAccess[toolUnhideRecommendation] = Write
}

// inSection prefixes each output path of want with a what_to_watch section.
func inSection(section string, want map[string]any) map[string]any {
	out := make(map[string]any, len(want))
	for path, v := range want {
		out[section+"."+path] = v
	}

	return out
}

// sectionPaths prefixes each output path with a what_to_watch section.
func sectionPaths(section string, paths ...string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		out = append(out, section+"."+p)
	}

	return out
}

// recommendationCases run through the shared account-tool tests, which
// answer one route per call: what_to_watch is covered there by type movie,
// its one-request form, and by the tests below for the other types.
var recommendationCases = []accountCase{
	{
		tool: toolWhatToWatch, args: typeArg(typeMovie), route: routeMovieRecommendations, fixture: fixtureMovieRecs,
		want: merge(map[string]any{argType: typeMovie}, inSection(sectionMovies, map[string]any{
			pathFirstTitle: testMovieTitle, pathFirstIDSlug: testMovieSlug, pathFirstIDTrakt: 481,
			"items.1.title": "Untitled", pathSecondGenres: []any{},
		})),
		absent: append(sectionPaths(sectionMovies, testFavoritedBy, "items.1.year", "items.0.ids.plex"), sectionShows, sectionUpNext),
	},
	{
		tool: toolHideRecommendation, args: movieItem(testMovieSlug),
		route: "DELETE /recommendations/movies/" + testMovieSlug, status: http.StatusNoContent, object: true,
		want: map[string]any{keyHidden: true, argType: itemMovie, argID: testMovieSlug},
	},
	{
		tool: toolHideRecommendation, args: showItem(testShowSlug),
		route: "DELETE /recommendations/shows/" + testShowSlug, status: http.StatusNoContent, object: true,
		want: map[string]any{keyHidden: true, argType: itemShow, argID: testShowSlug},
	},
	{
		tool: toolUnhideRecommendation, args: movieItem(testMovieSlug),
		route: routeHiddenRecsRemove, fixture: "hidden_recommendations_remove", object: true,
		want: map[string]any{keyUnhidden: true, argType: itemMovie, argID: testMovieSlug},
	},
	{
		tool: toolUnhideRecommendation, args: showItem(testShowSlug),
		route: routeHiddenRecsRemove, fixture: "hidden_recommendations_not_found", object: true,
		want: map[string]any{keyUnhidden: false, argType: itemShow, argID: testShowSlug},
	},
}

// TestWhatToWatchMovieArguments checks the one-request form forwards
// ignore_collected and ignore_watchlisted only when the caller set them,
// always asks for full items, and bounds limit and type before any request.
func TestWhatToWatchMovieArguments(t *testing.T) {
	t.Parallel()

	with := func(extra map[string]any) map[string]any { return merge(typeArg(typeMovie), extra) }
	cases := []argCase{
		{
			name: "movie defaults", tool: toolWhatToWatch, args: with(nil), route: routeMovieRecommendations, body: emptyList,
			wantQuery: map[string]string{fieldLimit: strconv.Itoa(defaultLimit), queryExtended: extendedFull},
			noQuery:   []string{argIgnoreCollected, argIgnoreWatchlisted, fieldPage},
		},
		{
			name: "both true", tool: toolWhatToWatch, args: with(map[string]any{argIgnoreCollected: true, argIgnoreWatchlisted: true}),
			route: routeMovieRecommendations, body: emptyList,
			wantQuery: map[string]string{argIgnoreCollected: queryTrue, argIgnoreWatchlisted: queryTrue},
		},
		{
			name: "collected false only", tool: toolWhatToWatch, args: with(map[string]any{argIgnoreCollected: false}),
			route: routeMovieRecommendations, body: emptyList,
			wantQuery: map[string]string{argIgnoreCollected: queryFalse},
			noQuery:   []string{argIgnoreWatchlisted},
		},
		{
			name: "watchlisted only", tool: toolWhatToWatch, args: with(map[string]any{argIgnoreWatchlisted: true}),
			route: routeMovieRecommendations, body: emptyList,
			wantQuery: map[string]string{argIgnoreWatchlisted: queryTrue},
			noQuery:   []string{argIgnoreCollected},
		},
		{
			name: "limit max", tool: toolWhatToWatch, args: with(map[string]any{fieldLimit: maxLimit}), route: routeMovieRecommendations, body: emptyList,
			wantQuery: map[string]string{fieldLimit: strconv.Itoa(maxLimit)},
		},
		{
			name: "limit one", tool: toolWhatToWatch, args: with(map[string]any{fieldLimit: 1}), route: routeMovieRecommendations, body: emptyList,
			wantQuery: map[string]string{fieldLimit: "1"},
		},
		{name: "limit over max", tool: toolWhatToWatch, args: with(map[string]any{fieldLimit: maxLimit + 1}), wantErr: invalid(fieldLimit)},
		{name: "limit negative", tool: toolWhatToWatch, args: with(map[string]any{fieldLimit: -1}), wantErr: invalid(fieldLimit)},
		{name: "all limit over max", tool: toolWhatToWatch, args: map[string]any{fieldLimit: maxLimit + 1}, wantErr: invalid(fieldLimit)},
		{name: "type episode", tool: toolWhatToWatch, args: typeArg(itemEpisode), wantErr: invalid(fieldType)},
		{name: "type plural", tool: toolWhatToWatch, args: typeArg("movies"), wantErr: invalid(fieldType)},
		{name: "type all upper case", tool: toolWhatToWatch, args: typeArg("ALL"), wantErr: invalid(fieldType)},
	}

	runArgCases(t, cases)
}

// whatToWatchHarness answers the three what_to_watch routes with their
// fixtures.
func whatToWatchHarness(t *testing.T, opts ...harnessOption) *harness {
	t.Helper()

	h := newHarness(t, opts...)
	h.trakt.respond(routeMovieRecommendations, http.StatusOK, fixture(t, fixtureMovieRecs), nil)
	h.trakt.respond(routeShowRecommendations, http.StatusOK, fixture(t, fixtureShowRecs), nil)
	h.trakt.respond(routeUpNext, http.StatusOK, fixture(t, fixtureUpNext), nil)

	return h
}

// mergeAll merges every map into one, later keys winning.
func mergeAll(maps ...map[string]any) map[string]any {
	out := map[string]any{}
	for _, m := range maps {
		out = merge(out, m)
	}

	return out
}

// seenRoutes lists the "METHOD path" of every request Trakt received.
func seenRoutes(h *harness) []string {
	var out []string
	for _, r := range h.trakt.seen() {
		out = append(out, r.Method+" "+r.URL.Path)
	}

	slices.Sort(out)

	return out
}

// TestWhatToWatchSectionsByType checks each type fetches exactly its
// sections, one request each, and returns no other section.
func TestWhatToWatchSectionsByType(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		args       map[string]any
		wantType   string
		wantRoutes []string
		want       map[string]any
		absent     []string
	}{
		{
			name: "default is all", args: map[string]any{}, wantType: typeAll,
			wantRoutes: []string{routeMovieRecommendations, routeShowRecommendations, routeUpNext},
			want: mergeAll(
				inSection(sectionMovies, map[string]any{pathFirstTitle: testMovieTitle}),
				inSection(sectionShows, map[string]any{pathFirstTitle: testShowTitle, pathSecondTitle: "Better Call Saul"}),
				inSection(sectionUpNext, map[string]any{pathFirstShowTitle: testShowTitle, "items.0.next_episode.season": 2}),
			),
			absent: sectionPaths(sectionUpNext, "page"),
		},
		{
			name: "all", args: typeArg(typeAll), wantType: typeAll,
			wantRoutes: []string{routeMovieRecommendations, routeShowRecommendations, routeUpNext},
			want: mergeAll(
				inSection(sectionMovies, map[string]any{pathFirstTitle: testMovieTitle}),
				inSection(sectionShows, map[string]any{pathFirstTitle: testShowTitle}),
				inSection(sectionUpNext, map[string]any{pathFirstShowTitle: testShowTitle}),
			),
		},
		{
			name: typeShow, args: typeArg(typeShow), wantType: typeShow,
			wantRoutes: []string{routeShowRecommendations, routeUpNext},
			want: merge(
				inSection(sectionShows, map[string]any{pathFirstTitle: testShowTitle, "items.0.network": "AMC"}),
				inSection(sectionUpNext, map[string]any{"items.1.show.ids.trakt": 59660}),
			),
			absent: append(sectionPaths(sectionShows, testFavoritedBy), sectionMovies),
		},
		{
			name: typeMovie, args: typeArg(typeMovie), wantType: typeMovie,
			wantRoutes: []string{routeMovieRecommendations},
			want:       inSection(sectionMovies, map[string]any{pathFirstTitle: testMovieTitle}),
			absent:     []string{sectionShows, sectionUpNext},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := whatToWatchHarness(t)

			var out any

			res := h.ok(toolWhatToWatch, tc.args, &out)

			if got, _ := lookup(out, argType); got != tc.wantType {
				t.Errorf("type = %v, want %s", got, tc.wantType)
			}

			for path, want := range tc.want {
				got, ok := lookup(out, path)
				if !ok {
					t.Errorf("no field %q in %s", path, resultText(res))
					continue
				}

				if fmt.Sprint(got) != fmt.Sprint(want) {
					t.Errorf("%s = %v, want %v", path, got, want)
				}
			}

			for _, path := range tc.absent {
				if got, ok := lookup(out, path); ok {
					t.Errorf("field %q = %v, want it absent", path, got)
				}
			}

			want := slices.Clone(tc.wantRoutes)
			slices.Sort(want)

			if got := seenRoutes(h); !slices.Equal(got, want) {
				t.Errorf("Trakt requests = %v, want %v", got, want)
			}
		})
	}
}

// TestWhatToWatchQueries checks the requests of a type all call: limit goes
// to every section, the ignore flags only to the recommendations, and up
// next asks for page 1 only.
func TestWhatToWatchQueries(t *testing.T) {
	t.Parallel()

	h := whatToWatchHarness(t)

	var out WhatToWatch

	h.ok(toolWhatToWatch, map[string]any{fieldLimit: 1, argIgnoreCollected: true, argIgnoreWatchlisted: false}, &out)

	for _, r := range h.trakt.seen() {
		checkWhatToWatchQuery(t, r.Method+" "+r.URL.Path, r.URL.Query())
	}

	// The fixtures hold 2 items per section: limit 1 must cut every section,
	// whatever Trakt sends.
	if out.Movies == nil || out.Shows == nil || out.UpNext == nil {
		t.Fatalf("sections = %+v, want all three", out)
	}

	if len(out.Movies.Items) != 1 || len(out.Shows.Items) != 1 || len(out.UpNext.Items) != 1 {
		t.Errorf("items = %d movies, %d shows, %d up next, want 1 each", len(out.Movies.Items), len(out.Shows.Items), len(out.UpNext.Items))
	}
}

// checkWhatToWatchQuery checks one request of TestWhatToWatchQueries.
func checkWhatToWatchQuery(t *testing.T, route string, q url.Values) {
	t.Helper()

	if got := q.Get(fieldLimit); got != "1" {
		t.Errorf("%s: limit = %q, want 1", route, got)
	}

	if got := q.Get(queryExtended); got != extendedFull {
		t.Errorf("%s: extended = %q, want %s", route, got, extendedFull)
	}

	if route != routeUpNext {
		if q.Get(argIgnoreCollected) != queryTrue || q.Get(argIgnoreWatchlisted) != queryFalse {
			t.Errorf("%s: ignore flags = %q/%q, want true/false", route, q.Get(argIgnoreCollected), q.Get(argIgnoreWatchlisted))
		}

		return
	}

	if got := q.Get(fieldPage); got != "1" {
		t.Errorf("up next page = %q, want 1", got)
	}

	for _, k := range []string{argIgnoreCollected, argIgnoreWatchlisted} {
		if q.Has(k) {
			t.Errorf("up next query has %s, want none", k)
		}
	}
}

// TestWhatToWatchFailsWhole checks one failing section fails the whole call,
// with the failing section's error and no partial result.
func TestWhatToWatchFailsWhole(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name, failing string
		status        int
		want          string
	}{
		{name: "up next server error", failing: routeUpNext, status: http.StatusInternalServerError, want: fmt.Sprintf(msgServerFormat, http.StatusInternalServerError)},
		{name: "movie recommendations not found", failing: routeMovieRecommendations, status: http.StatusNotFound, want: msgNotFound},
		{name: "show recommendations VIP", failing: routeShowRecommendations, status: http.StatusUpgradeRequired, want: msgVIPRequired},
		{name: "show recommendations locked", failing: routeShowRecommendations, status: http.StatusLocked, want: msgLocked},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := whatToWatchHarness(t)
			h.trakt.respond(tc.failing, tc.status, emptyObject, nil)
			h.fail(toolWhatToWatch, map[string]any{}, tc.want)
		})
	}
}

// TestWhatToWatchMalformedSection checks a section Trakt answers with an
// unreadable body fails the call instead of returning the other sections.
func TestWhatToWatchMalformedSection(t *testing.T) {
	t.Parallel()

	h := whatToWatchHarness(t)
	h.trakt.respond(routeShowRecommendations, http.StatusOK, `{"not":"a list"`, nil)
	h.fail(toolWhatToWatch, typeArg(typeShow), msgInternal)
}

// TestWhatToWatchChargesOneTokenPerTraktCall checks the rate limiter charges
// each Trakt request: a bucket of 3 per minute allows one type all call, or
// one type show call plus one other call, or three type movie calls.
func TestWhatToWatchChargesOneTokenPerTraktCall(t *testing.T) {
	t.Parallel()

	const perMin = 3

	cases := []struct {
		name    string
		allowed []map[string]any
	}{
		{name: typeAll, allowed: []map[string]any{{}}},
		{name: typeShow, allowed: []map[string]any{typeArg(typeShow), typeArg(typeMovie)}},
		{name: typeMovie, allowed: []map[string]any{typeArg(typeMovie), typeArg(typeMovie), typeArg(typeMovie)}},
	}

	for _, tc := range cases {
		for _, global := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s global=%v", tc.name, global), func(t *testing.T) {
				t.Parallel()

				// The bucket under test holds perMin tokens; the other one
				// is wide enough never to refuse.
				l := limits.New(perMin, perMin)
				if global {
					l = limits.New(maxLimit, maxLimit, limits.WithGlobal(perMin))
				}

				h := whatToWatchHarness(t, withLimiter(l))

				for _, args := range tc.allowed {
					h.ok(toolWhatToWatch, args, nil)
				}

				res := h.call(toolWhatToWatch, typeArg(typeMovie))
				if !res.IsError || !strings.HasPrefix(resultText(res), msgRateLimitedPrefix) {
					t.Fatalf("call past %d tokens = %s, want rate limited", perMin, resultText(res))
				}
			})
		}
	}
}

func TestWhatToWatchTraktCalls(t *testing.T) {
	t.Parallel()

	cases := map[string]int{"": 3, typeAll: 3, typeShow: 2, typeMovie: 1, "episode": 1, "ALL": 1}
	for typ, want := range cases {
		if got := (WhatToWatchArgs{Type: typ}).traktCalls(); got != want {
			t.Errorf("traktCalls(type %q) = %d, want %d", typ, got, want)
		}
	}

	if got := traktCalls(SearchArgs{}); got != 1 {
		t.Errorf("traktCalls(SearchArgs) = %d, want 1", got)
	}
}

// TestHideUnhideRoundTripPaths hides then unhides the same item and checks
// both requests: the hide path carries the id, the unhide body names the
// same id under the right type.
func TestHideUnhideRoundTripPaths(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name, typ, id, hidePath, bodyType string
		wantIDs                           SyncIDs
	}{
		{
			name: "movie slug", typ: typeMovie,
			id: testMovieSlug, hidePath: "/recommendations/movies/" + testMovieSlug, bodyType: mediaMovies,
			wantIDs: SyncIDs{Slug: testMovieSlug},
		},
		{
			name: "movie trakt id", typ: typeMovie,
			id: testMovieTraktID, hidePath: "/recommendations/movies/" + testMovieTraktID, bodyType: mediaMovies,
			wantIDs: SyncIDs{Trakt: 481},
		},
		{
			name: "movie imdb", typ: typeMovie,
			id: testMovieIMDb, hidePath: "/recommendations/movies/" + testMovieIMDb, bodyType: mediaMovies,
			wantIDs: SyncIDs{IMDb: testMovieIMDb},
		},
		{
			name: "show slug", typ: typeShow,
			id: testShowSlug, hidePath: "/recommendations/shows/" + testShowSlug, bodyType: mediaShows,
			wantIDs: SyncIDs{Slug: testShowSlug},
		},
		{
			name: "show imdb", typ: typeShow,
			id: testShowIMDb, hidePath: "/recommendations/shows/" + testShowIMDb, bodyType: mediaShows,
			wantIDs: SyncIDs{IMDb: testShowIMDb},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			h.trakt.respond("DELETE "+tc.hidePath, http.StatusNoContent, "", nil)
			log := captureBodies(h, routeHiddenRecsRemove, http.StatusOK, fixture(t, "hidden_recommendations_remove"))

			args := itemArg(tc.typ, tc.id)
			h.ok(toolHideRecommendation, args, nil)
			h.ok(toolUnhideRecommendation, args, nil)

			seen := h.trakt.seen()
			if len(seen) != 2 {
				t.Fatalf("Trakt requests = %d, want 2", len(seen))
			}

			if seen[0].Method != http.MethodDelete || seen[0].URL.Path != tc.hidePath {
				t.Errorf("hide request = %s %s, want DELETE %s", seen[0].Method, seen[0].URL.Path, tc.hidePath)
			}

			bodies := log.all()
			if len(bodies) != 1 {
				t.Fatalf("unhide bodies = %d, want 1", len(bodies))
			}

			// Decode to a generic map so the literal JSON keys are checked,
			// not the encoding struct's tags.
			var body map[string][]struct {
				IDs map[string]any `json:"ids"`
			}
			if err := json.Unmarshal([]byte(bodies[0]), &body); err != nil {
				t.Fatalf("decode unhide body %q: %v", bodies[0], err)
			}

			if len(body) != 1 || len(body[tc.bodyType]) != 1 {
				t.Fatalf("unhide body = %s, want one %s entry only", bodies[0], tc.bodyType)
			}

			got := body[tc.bodyType][0].IDs
			if len(got) != 1 {
				t.Errorf("unhide ids = %v, want exactly one id", got)
			}

			want, err := json.Marshal(tc.wantIDs)
			if err != nil {
				t.Fatal(err)
			}

			gotRaw, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}

			if string(gotRaw) != string(want) {
				t.Errorf("unhide ids = %s, want %s", gotRaw, want)
			}
		})
	}
}

// TestHideUnhideRejectBadIDs checks that ids are validated before Trakt is
// called: no traversal, no person or episode id forms.
func TestHideUnhideRejectBadIDs(t *testing.T) {
	t.Parallel()

	cases := []argCase{}

	for _, tool := range []string{toolHideRecommendation, toolUnhideRecommendation} {
		for _, typ := range []string{typeMovie, typeShow} {
			for _, bad := range []string{"", traversalID, personIMDb, "Breaking Bad", "481\n"} {
				cases = append(cases, argCase{
					name: tool + " " + typ + " " + strconv.Quote(bad), tool: tool, args: itemArg(typ, bad), wantErr: invalid(fieldID),
				})
			}
		}
	}

	runArgCases(t, cases)
}

// TestHideRecommendationNotFound maps Trakt's 404 for an unknown item.
func TestHideRecommendationNotFound(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fail(toolHideRecommendation, movieItem("unknown-movie"), msgNotFound)
	h.fail(toolHideRecommendation, showItem("unknown-show"), msgNotFound)
}
