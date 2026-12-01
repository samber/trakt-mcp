package tools

import (
	"net/http"
	"strings"
	"testing"
)

const (
	toolListPopular       = "list_popular"
	toolListAnticipated   = "list_anticipated"
	routeMoviesPrefix     = "GET /movies/"
	routeShowsPrefix      = "GET /shows/"
	routeSuffixWeekly     = "/weekly"
	routeSegmentTrending  = "trending"
	routeSegmentPopular   = "popular"
	routeSegmentAnticipat = "anticipated"
	routeSegmentFavorited = "favorited"
	routeSegmentPlayed    = "played"
	routeSegmentWatched   = "watched"
)

// rankingTool is one ranking and the Trakt path segment it reads; periodic is
// true for the rankings that end the path with a period. metric is the metric
// argument that selects the ranking on list_popular, empty for the others.
type rankingTool struct {
	tool, segment string
	periodic      bool
	metric        string
}

// name tells the rankings apart in test names: several share a tool.
func (r rankingTool) name() string {
	if r.metric != "" {
		return r.tool + "-" + r.metric
	}

	return r.tool
}

// args are the arguments of the ranking for a type.
func (r rankingTool) args(typ string) map[string]any {
	if r.metric == "" {
		return typeArg(typ)
	}

	return chartArgs(r.metric, typeArg(typ))
}

var rankingTools = []rankingTool{
	{tool: toolTrending, segment: routeSegmentTrending},
	{tool: toolListPopular, segment: routeSegmentPopular},
	{tool: toolListAnticipated, segment: routeSegmentAnticipat},
	{tool: toolListPopular, segment: routeSegmentFavorited, periodic: true, metric: metricFavorited},
	{tool: toolListPopular, segment: routeSegmentPlayed, periodic: true, metric: metricPlayed},
	{tool: toolListPopular, segment: routeSegmentWatched, periodic: true, metric: metricWatched},
}

// route is the Trakt route the ranking reads for a type with the default
// period.
func (r rankingTool) route(typ string) string {
	base := routeMoviesPrefix
	if typ == typeShow {
		base = routeShowsPrefix
	}

	if r.periodic {
		return base + r.segment + routeSuffixWeekly
	}

	return base + r.segment
}

// TestRankingToolsRouteByType requires each type to reach its own Trakt
// endpoint, to answer under its own type and to make exactly one request.
func TestRankingToolsRouteByType(t *testing.T) {
	t.Parallel()

	for _, r := range rankingTools {
		for _, typ := range []string{typeMovie, typeShow} {
			t.Run(r.name()+"/"+typ, func(t *testing.T) {
				t.Parallel()

				h := newHarness(t)
				h.trakt.respond(r.route(typ), http.StatusOK, emptyList, nil)

				var out typedOut[Listing[any]]

				h.ok(r.tool, r.args(typ), &out)

				if out.Type != typ {
					t.Errorf("type = %q, want %q", out.Type, typ)
				}

				seen := h.trakt.seen()
				if len(seen) != 1 || seen[0].URL.Path != r.route(typ)[len("GET "):] {
					t.Errorf("requests = %v, want one to %s", seen, r.route(typ))
				}
			})
		}
	}
}

// TestRankingToolsNotFound requires a Trakt 404 to give the not-found tool
// error for both types.
func TestRankingToolsNotFound(t *testing.T) {
	t.Parallel()

	for _, r := range rankingTools {
		for _, typ := range []string{typeMovie, typeShow} {
			t.Run(r.name()+"/"+typ, func(t *testing.T) {
				t.Parallel()

				newHarness(t).fail(r.tool, r.args(typ), msgNotFound)
			})
		}
	}
}

// TestRankingToolsRefuseOtherTypes requires a type other than movie and show,
// an empty or upper-case one included, to fail before any Trakt call.
func TestRankingToolsRefuseOtherTypes(t *testing.T) {
	t.Parallel()

	var cases []argCase

	for _, r := range rankingTools {
		for _, typ := range []string{typeSeason, typeEpisode, itemPerson, "", typeUpperCase, typeUpperCaseShow} {
			cases = append(cases, argCase{name: r.name() + " type " + typ, tool: r.tool, args: r.args(typ), wantErr: invalid(fieldType)})
		}
	}

	runArgCases(t, cases)
}

// TestLegacyRankingToolsRemoved requires the per-type rankings to be gone.
func TestLegacyRankingToolsRemoved(t *testing.T) {
	t.Parallel()

	var legacy []string

	for _, r := range rankingTools {
		for _, typ := range []string{mediaMovies, mediaShows} {
			legacy = append(legacy, "fetch_"+r.segment+"_"+typ)
		}
	}

	requireToolsRemoved(t, legacy...)
}

// TestBareTypeToolsRefuseSeasonAndEpisode pins what a season or an episode
// argument does on a tool that takes a type and no id: the input schema lists
// no such property and forbids additional ones, so the call fails before any
// handler or Trakt request runs, for a movie and for a TV show alike.
func TestBareTypeToolsRefuseSeasonAndEpisode(t *testing.T) {
	t.Parallel()

	const schemaRejection = "unexpected additional properties"

	bare := map[string]map[string]any{
		toolListRecommendations: {},
		toolSearch:              {fieldQuery: "matrix"},
		toolListPersonCredits:   {argID: testPersonSlug},
	}
	for _, r := range rankingTools {
		bare[r.tool] = map[string]any{}
	}

	for tool, base := range bare {
		for _, typ := range []string{typeMovie, typeShow} {
			for _, extra := range []string{fieldSeason, fieldEpisode} {
				t.Run(tool+"/"+typ+"/"+extra, func(t *testing.T) {
					t.Parallel()

					h := newHarness(t)
					res := h.call(tool, merge(merge(typeArg(typ), base), map[string]any{extra: 1}))

					if !res.IsError || !strings.Contains(resultText(res), schemaRejection) || !strings.Contains(resultText(res), extra) {
						t.Errorf("result = %v %q, want a schema rejection naming %s", res.IsError, resultText(res), extra)
					}

					if got := len(h.trakt.seen()); got != 0 {
						t.Errorf("Trakt requests = %d, want 0", got)
					}
				})
			}
		}
	}
}

// TestListPopularMetricArguments covers the pivots of list_popular's metric
// and period: the default metric, a period on the period-less popularity
// ranking, and unknown or wrongly cased values.
func TestListPopularMetricArguments(t *testing.T) {
	t.Parallel()

	runArgCases(t, []argCase{
		{name: "metric omitted is popular", tool: toolListPopular, args: typeArg(typeMovie), route: "GET /movies/popular", body: emptyList},
		{name: "metric popular explicit", tool: toolListPopular, args: chartArgs(metricPopular, typeArg(typeShow)), route: "GET /shows/popular", body: emptyList},
		{name: "metric favorited", tool: toolListPopular, args: chartArgs(metricFavorited, typeArg(typeMovie)), route: "GET /movies/favorited/weekly", body: emptyList},
		{name: "metric played", tool: toolListPopular, args: chartArgs(metricPlayed, typeArg(typeShow)), route: "GET /shows/played/weekly", body: emptyList},
		{name: "metric watched", tool: toolListPopular, args: chartArgs(metricWatched, typeArg(typeMovie)), route: "GET /movies/watched/weekly", body: emptyList},
		{name: "period with popular", tool: toolListPopular, args: merge(typeArg(typeMovie), map[string]any{fieldPeriod: periodWeekly}), wantErr: invalid(fieldPeriod)},
		{name: "period with explicit popular", tool: toolListPopular, args: merge(chartArgs(metricPopular, typeArg(typeShow)), map[string]any{fieldPeriod: periodAll}), wantErr: invalid(fieldPeriod)},
		{name: "unknown period with popular", tool: toolListPopular, args: merge(typeArg(typeMovie), map[string]any{fieldPeriod: "hourly"}), wantErr: invalid(fieldPeriod)},
		{name: "metric unknown", tool: toolListPopular, args: chartArgs("collected", typeArg(typeMovie)), wantErr: invalid(fieldMetric)},
		{name: "metric wrong case", tool: toolListPopular, args: chartArgs("Watched", typeArg(typeMovie)), wantErr: invalid(fieldMetric)},
		{name: "metric path injection", tool: toolListPopular, args: chartArgs(traversalID, typeArg(typeMovie)), wantErr: invalid(fieldMetric)},
		{name: "metric with bad type", tool: toolListPopular, args: chartArgs(metricWatched, typeArg(typeSeason)), wantErr: invalid(fieldType)},
	})
}

// TestListPopularEchoesMetric requires the output to repeat the metric, the
// default one included.
func TestListPopularEchoesMetric(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ metric, want, route string }{
		{"", metricPopular, "GET /movies/popular"},
		{metricFavorited, metricFavorited, "GET /movies/favorited/weekly"},
		{metricPlayed, metricPlayed, "GET /movies/played/weekly"},
		{metricWatched, metricWatched, "GET /movies/watched/weekly"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			h.trakt.respond(tc.route, http.StatusOK, emptyList, nil)

			var out struct {
				Type   string `json:"type"`
				Metric string `json:"metric"`
			}

			args := typeArg(typeMovie)
			if tc.metric != "" {
				args = chartArgs(tc.metric, args)
			}

			h.ok(toolListPopular, args, &out)

			if out.Metric != tc.want || out.Type != typeMovie {
				t.Errorf("type %q metric %q, want %q and %q", out.Type, out.Metric, typeMovie, tc.want)
			}
		})
	}
}
