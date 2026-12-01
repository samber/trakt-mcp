package tools

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

const (
	testMovieSlug  = "the-matrix-1999"
	testMovieTitle = "The Matrix"
	testMovieIMDb  = "tt0133093"
	// routeMovieSlug is the Trakt path prefix of the test movie.
	routeMovieSlug = "/movies/" + testMovieSlug

	toolFetchBoxofficeMovies = "list_boxoffice"
	toolListRelated          = "list_related"

	pathFirstMovieTitle   = "items.0.movie.title"
	pathFirstIDSlug       = "items.0.ids.slug"
	pathSecondMovieGenres = "items.1.movie.genres"
	pathFirstPlayCount    = "items.0.play_count"
	keyGuestStars         = "guest_stars"
	pathFirstIDTrakt      = "items.0.ids.trakt"
	pathFirstWatcherCount = "items.0.watcher_count"
)

func init() { catalogCaseSets = append(catalogCaseSets, movieCases) }

func movieRef(id string) map[string]any { return map[string]any{fieldID: id} }

var movieCases = []catalogCase{
	{
		tool: toolListPopular, args: merge(typeArg(typeMovie), pagedArgs), route: "GET /movies/popular", fixture: "movie_popular", headers: pagedHeaders,
		wantQuery: map[string]string{fieldPage: "1", fieldLimit: "2", queryExtended: extendedFull},
		want: merge(map[string]any{argType: typeMovie, fieldMetric: metricPopular}, inItem(map[string]any{
			pathFirstTitle: testMovieTitle, "items.0.year": 1999, pathFirstIDTrakt: 481, pathFirstIDSlug: testMovieSlug,
			"items.0.ids.imdb": testMovieIMDb, "items.0.ids.tmdb": 603, "items.0.rating": 8.7, "items.0.votes": 60000,
			"items.0.overview": "A hacker learns the truth.", "items.0.runtime": 136, "items.0.certification": "R",
			"items.0.released": "1999-03-31", "items.0.genres": []any{"action", "science-fiction"},
			pathSecondGenres: []any{}, pathPageCount: 3, "page.item_count": 6,
		})),
		absent: inItemPaths([]string{"items.0.tagline", keyImages, "items.0.ids.plex"}),
	},
	{
		tool: toolListAnticipated, args: typeArg(typeMovie), route: "GET /movies/anticipated", fixture: "movie_anticipated",
		want: merge(map[string]any{argType: typeMovie}, inItem(map[string]any{"items.0.list_count": 5000, pathFirstMovieTitle: testMovieTitle, pathSecondMovieGenres: []any{}})),
	},
	{
		tool: toolListPopular, args: chartArgs(metricFavorited, merge(typeArg(typeMovie), map[string]any{fieldPeriod: periodMonthly})), route: "GET /movies/favorited/monthly", fixture: "movie_favorited",
		want: merge(map[string]any{argType: typeMovie, fieldMetric: metricFavorited}, inItem(map[string]any{"items.0.user_count": 800, "items.0.movie.ids.slug": testMovieSlug, pathSecondMovieGenres: []any{}})),
	},
	{
		tool: toolListPopular, args: chartArgs(metricPlayed, merge(typeArg(typeMovie), map[string]any{fieldPeriod: periodDaily})), route: "GET /movies/played/daily", fixture: "movie_played",
		want: merge(map[string]any{argType: typeMovie, fieldMetric: metricPlayed}, inItem(map[string]any{
			pathFirstWatcherCount: 70, pathFirstPlayCount: 140, "items.0.collected_count": 40, "items.0.collector_count": 30,
			pathFirstMovieTitle: testMovieTitle, pathSecondMovieGenres: []any{},
		})),
	},
	{
		tool: toolListPopular, args: chartArgs(metricWatched, typeArg(typeMovie)), route: "GET /movies/watched/weekly", fixture: "movie_watched",
		want: merge(map[string]any{argType: typeMovie, fieldMetric: metricWatched}, inItem(map[string]any{pathFirstWatcherCount: 90, pathFirstPlayCount: 180, "items.0.movie.ids.imdb": testMovieIMDb, pathSecondMovieGenres: []any{}})),
	},
	{
		tool: toolFetchBoxofficeMovies, args: map[string]any{}, route: "GET /movies/boxoffice", fixture: "movie_boxoffice",
		wantQuery: map[string]string{queryExtended: extendedFull},
		want:      map[string]any{"items.0.revenue": 123456789.0, pathFirstMovieTitle: testMovieTitle, "items.1.revenue": 5, pathSecondMovieGenres: []any{}},
		absent:    []string{fieldPage},
	},
	{
		tool: toolSearch, args: merge(typeArg(typeMovie), map[string]any{fieldQuery: "  matrix  "}), route: routeSearchMovie, fixture: "movie_search",
		wantQuery: map[string]string{"query": "matrix"},
		want: merge(map[string]any{argType: typeMovie}, inItem(map[string]any{
			"items.0.score": 97.5, pathFirstTitle: testMovieTitle, "items.0.year": 1999, pathFirstIDSlug: testMovieSlug,
			"items.1.score": 12.25, "items.1.ids.trakt": 2,
		})),
	},
	{
		tool: toolGetRatings, args: movieItem(testMovieSlug), route: "GET " + routeMovieSlug + "/ratings", fixture: "movie_ratings", object: true,
		want: map[string]any{keyRating: 8.7, keyVotes: 1000, "distribution": []any{10.0, 20.0, 30.0, 40.0, 50.0, 60.0, 70.0, 80.0, 90.0, 100.0}},
	},
	{
		tool: toolListVideos, args: movieItem(testMovieSlug), route: "GET " + routeMovieSlug + "/videos", fixture: "movie_videos",
		want: map[string]any{
			pathFirstTitle: "Official [Trailer]", "items.0.type": "trailer", "items.0.site": "youtube",
			"items.0.url": "https://www.youtube.com/watch?v=abc", "items.0.published_at": "1999-01-01T00:00:00.000Z",
			"items.0.markdown": `[Official \[Trailer\]](https://www.youtube.com/watch?v=abc)`,
			pathSecondTitle:    "Clip (1)", "items.1.markdown": `[Clip (1)](https://vimeo.com/a%28b%29)`,
		},
		absent: []string{"items.2"},
	},
	{
		tool: toolListRelated, args: merge(movieItem(testMovieSlug), pagedArgs), route: "GET " + routeMovieSlug + "/related", fixture: "movie_related", headers: pagedHeaders,
		wantQuery: map[string]string{fieldPage: "1", fieldLimit: "2"},
		want:      merge(map[string]any{argType: typeMovie}, inItem(map[string]any{pathFirstTitle: testMovieTitle, pathSecondGenres: []any{}, pathPageCount: 3})),
	},
	{
		tool: toolListPeople, args: movieItem(testMovieSlug), route: "GET " + routeMovieSlug + "/people", fixture: "movie_people", object: true,
		want: map[string]any{
			"cast.0.name": "Keanu Reeves", pathFirstCastChar: "Neo", "cast.0.ids.slug": "keanu-reeves",
			"crew.0.department": deptDirecting, "crew.0.members.0.name": "Lana Wachowski", "crew.0.members.0.job": jobDirector,
			"crew.1.department": "writing", "crew.1.members.0.job": "Writer",
		},
		absent: []string{keyGuestStars},
	},
}

func TestMovieToolArguments(t *testing.T) {
	t.Parallel()

	cases := []argCase{
		{name: "period default is weekly", tool: toolListPopular, args: chartArgs(metricFavorited, typeArg(typeMovie)), route: "GET /movies/favorited/weekly", body: emptyList},
		{name: "period yearly", tool: toolListPopular, args: chartArgs(metricPlayed, merge(typeArg(typeMovie), map[string]any{fieldPeriod: periodYearly})), route: "GET /movies/played/yearly", body: emptyList},
		{name: "period all", tool: toolListPopular, args: chartArgs(metricWatched, merge(typeArg(typeMovie), map[string]any{fieldPeriod: periodAll})), route: "GET /movies/watched/all", body: emptyList},
		{name: "period unknown", tool: toolListPopular, args: chartArgs(metricPlayed, merge(typeArg(typeMovie), map[string]any{fieldPeriod: "hourly"})), wantErr: invalid(fieldPeriod)},
		{name: "period wrong case", tool: toolListPopular, args: chartArgs(metricFavorited, merge(typeArg(typeMovie), map[string]any{fieldPeriod: "Weekly"})), wantErr: invalid(fieldPeriod)},
		{name: "period path injection", tool: toolListPopular, args: chartArgs(metricWatched, merge(typeArg(typeMovie), map[string]any{fieldPeriod: traversalID})), wantErr: invalid(fieldPeriod)},
		{name: nameLimit101, tool: toolListPopular, args: merge(typeArg(typeMovie), map[string]any{fieldLimit: 101}), wantErr: invalid(fieldLimit)},
		{name: namePage0, tool: toolListAnticipated, args: merge(typeArg(typeMovie), map[string]any{fieldPage: 0}), wantErr: invalid(fieldPage)},
		{name: "id slug", tool: toolGetRatings, args: movieItem(testMovieSlug), route: "GET " + routeMovieSlug + "/ratings", body: emptyObject, wantPath: routeMovieSlug + "/ratings"},
		{name: "id numeric", tool: toolListVideos, args: movieItem("481"), route: "GET /movies/481/videos", body: emptyList, wantPath: "/movies/481/videos"},
		{name: "id imdb title", tool: toolListPeople, args: movieItem(testMovieIMDb), route: "GET /movies/tt0133093/people", body: emptyObject, wantPath: "/movies/tt0133093/people"},
		{name: "id imdb person", tool: toolListPeople, args: movieItem(personIMDb), wantErr: invalid(fieldID)},
		{name: "id path traversal", tool: toolGetRatings, args: movieItem(traversalID), wantErr: invalid(fieldID)},
		{name: "id slash", tool: toolListRelated, args: movieItem("a/b"), wantErr: invalid(fieldID)},
		{name: "id query injection", tool: toolListVideos, args: movieItem("x?extended=full"), wantErr: invalid(fieldID)},
		{name: "id empty", tool: toolListPeople, args: movieItem(""), wantErr: invalid(fieldID)},
		{name: "id upper case", tool: toolListRelated, args: movieItem("The-Matrix"), wantErr: invalid(fieldID)},
		{name: "query empty", tool: toolSearch, args: searchArgs(typeMovie, ""), wantErr: invalid(fieldQuery)},
		{name: "query blank", tool: toolSearch, args: searchArgs(typeMovie, "   "), wantErr: invalid(fieldQuery)},
		{name: "query 200 runes", tool: toolSearch, args: searchArgs(typeMovie, strings.Repeat("é", maxQueryRunes)), route: routeSearchMovie, body: emptyList},
		{name: "query 201 runes", tool: toolSearch, args: searchArgs(typeMovie, strings.Repeat("é", maxQueryRunes+1)), wantErr: invalid(fieldQuery)},
	}

	runArgCases(t, cases)
}

// TestSearchMoviesEncodesQuery requires a query holding path and query
// delimiters to arrive as one encoded value on the unchanged path.
func TestSearchMoviesEncodesQuery(t *testing.T) {
	t.Parallel()

	const query = "a/b?c=d&e"

	h := newHarness(t)
	h.trakt.respond(routeSearchMovie, http.StatusOK, fixture(t, "movie_search"), nil)
	h.ok(toolSearch, searchArgs(typeMovie, query), nil)

	seen := h.trakt.seen()
	if len(seen) != 1 {
		t.Fatalf("Trakt requests = %d, want 1", len(seen))
	}

	if seen[0].URL.Path != "/search/movie" {
		t.Errorf("path = %q, want /search/movie", seen[0].URL.Path)
	}

	if got := seen[0].URL.Query()["query"]; !slices.Equal(got, []string{query}) {
		t.Errorf("query values = %q, want exactly %q", got, query)
	}
}

func TestMovieVideosMarkdownOptOut(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.trakt.respond("GET "+routeMovieSlug+"/videos", http.StatusOK, fixture(t, "movie_videos"), nil)

	var plain Listing[Video]

	h.ok(toolListVideos, merge(movieItem(testMovieSlug), map[string]any{argEmbedMarkdown: false}), &plain)

	if len(plain.Items) != 2 {
		t.Fatalf("items = %+v, want 2 (the javascript: video is dropped)", plain.Items)
	}

	for _, v := range plain.Items {
		if v.Markdown != "" || !strings.HasPrefix(v.URL, "https://") {
			t.Errorf("video = %+v, want a plain https url and no markdown", v)
		}
	}
}

// TestMovieNotFoundIsToolError requires every movie tool to turn a Trakt 404
// into the "not found" tool error.
func TestMovieNotFoundIsToolError(t *testing.T) {
	t.Parallel()

	for _, tc := range movieCases {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			newHarness(t).fail(tc.tool, tc.args, msgNotFound)
		})
	}
}
