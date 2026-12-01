package tools

import (
	"context"

	"github.com/samber/trakt-mcp/internal/trakt"
)

const (
	// rankingTypeNote ends the description of every ranking: the type
	// argument is the only choice between the movie and the TV show list.
	rankingTypeNote = " item.page holds the paging. type is movie or show (a TV show). Takes limit and page."
	// periodNote explains the period argument of the period-based rankings.
	periodNote = " period is daily, weekly, monthly, yearly or all (default weekly)."
	// chartNote keeps Trakt-wide charts apart from the user's own data,
	// which "most watched" and "most played" requests often mean.
	chartNote = " This is a chart over every Trakt user; the user's own watched movies and TV shows are in list_user_watched."
	// fieldMetric names the metric argument of list_popular in tool errors.
	fieldMetric = "metric"
	// The charts list_popular serves: the overall popularity ranking, then
	// the period-based charts.
	metricPopular   = "popular"
	metricFavorited = "favorited"
	metricPlayed    = "played"
	metricWatched   = "watched"
)

// popularMetrics lists the values of the metric argument of list_popular.
var popularMetrics = []string{metricPopular, metricFavorited, metricPlayed, metricWatched}

// ListRankingArgs are the arguments of the rankings without a period.
type ListRankingArgs struct {
	TypeArg
	PageArgs
}

// ListPopularArgs are the arguments of list_popular.
type ListPopularArgs struct {
	TypeArg
	PageArgs
	Metric string `json:"metric,omitempty" jsonschema:"popular (default), favorited, played or watched"`
	Period string `json:"period,omitempty" jsonschema:"daily, weekly, monthly, yearly or all (default weekly); only with metric favorited, played or watched"`
}

// PopularChart is the output of list_popular: Type and Metric repeat the
// arguments, and Item holds the chart in the shape of that metric and type.
type PopularChart struct {
	Type   string `json:"type"   jsonschema:"repeats the type argument"`
	Metric string `json:"metric" jsonschema:"repeats the metric argument, popular when omitted"`
	Item   any    `json:"item"   jsonschema:"the chart for that metric and type"`
}

// resultCount reports the item's own count, so logs and metrics read the
// same as for the handler that built it.
func (c PopularChart) resultCount() int { return resultCount(c.Item) }

// The handler of each type of every ranking.
var (
	trendingHandlers = typeHandlers[PageArgs]{
		movie: widen(func(ctx context.Context, c *trakt.UserClient, p PageArgs) (Listing[TrendingMovie], error) {
			return fetchTrendingMovies(ctx, c, TrendingMoviesArgs{PageArgs: p})
		}),
		show: widen(func(ctx context.Context, c *trakt.UserClient, p PageArgs) (Listing[TrendingShow], error) {
			return fetchTrendingShows(ctx, c, ShowListArgs{PageArgs: p})
		}),
	}
	popularHandlers = typeHandlers[PageArgs]{
		movie: widen(func(ctx context.Context, c *trakt.UserClient, p PageArgs) (Listing[Movie], error) {
			return fetchPopularMovies(ctx, c, MovieListArgs{PageArgs: p})
		}),
		show: widen(func(ctx context.Context, c *trakt.UserClient, p PageArgs) (Listing[Show], error) {
			return fetchPopularShows(ctx, c, ShowListArgs{PageArgs: p})
		}),
	}
	anticipatedHandlers = typeHandlers[PageArgs]{
		movie: widen(func(ctx context.Context, c *trakt.UserClient, p PageArgs) (Listing[AnticipatedMovie], error) {
			return fetchAnticipatedMovies(ctx, c, MovieListArgs{PageArgs: p})
		}),
		show: widen(func(ctx context.Context, c *trakt.UserClient, p PageArgs) (Listing[AnticipatedShow], error) {
			return fetchAnticipatedShows(ctx, c, ShowListArgs{PageArgs: p})
		}),
	}
	favoritedHandlers = typeHandlers[PeriodShowArgs]{movie: widen(fetchFavoritedMovies), show: widen(fetchFavoritedShows)}
	playedHandlers    = typeHandlers[PeriodShowArgs]{movie: widen(fetchPlayedMovies), show: widen(fetchPlayedShows)}
	watchedHandlers   = typeHandlers[PeriodShowArgs]{movie: widen(fetchWatchedMovies), show: widen(fetchWatchedShows)}
)

func registerRankingTools(s *Server) {
	Register(s, Spec{
		Name: "list_trending", Title: "List trending", Access: Read,
		Description: "List the movies or TV shows most watched on Trakt right now, returned as {type, item}: item.items is a list of " +
			"{watchers, movie} (type movie) or {watchers, show} (type show), with how many people are watching each." + rankingTypeNote,
	}, listTrending)
	Register(s, Spec{
		Name: "list_popular", Title: "List popular", Access: Read,
		Description: "List a Trakt-wide chart of movies or TV shows, returned as {type, metric, item}: item.items is a list of movies (type movie) or TV shows (type show), " +
			"in the shape of the metric. metric popular (default) ranks by rating and votes; " +
			"favorited ranks by the users who favorited the title in the period (items {user_count, movie or show}); " +
			"played ranks by plays in the period and watched by the users who watched it in the period " +
			"(items {watcher_count, play_count, collected_count, collector_count, movie or show})." +
			periodNote + " period is refused with metric popular." + rankingTypeNote + chartNote,
	}, listPopular)
	Register(s, Spec{
		Name: "list_anticipated", Title: "List anticipated", Access: Read,
		Description: "List the most anticipated upcoming movies or TV shows, returned as {type, item}: item.items is a list of " +
			"{list_count, movie} (type movie) or {list_count, show} (type show), with the number of lists each is on." + rankingTypeNote,
	}, listAnticipated)
}

func listTrending(ctx context.Context, c *trakt.UserClient, in ListRankingArgs) (Typed, error) {
	return trendingHandlers.call(ctx, c, in.Type, in.PageArgs)
}

func listPopular(ctx context.Context, c *trakt.UserClient, in ListPopularArgs) (PopularChart, error) {
	if err := checkType(in.Type, typeMovie, typeShow); err != nil {
		return PopularChart{}, err
	}

	metric, err := oneOf(fieldMetric, in.Metric, metricPopular, popularMetrics)
	if err != nil {
		return PopularChart{}, err
	}

	var chart Typed

	periodic := PeriodShowArgs{PageArgs: in.PageArgs, Period: in.Period}

	switch metric {
	case metricFavorited:
		chart, err = favoritedHandlers.call(ctx, c, in.Type, periodic)
	case metricPlayed:
		chart, err = playedHandlers.call(ctx, c, in.Type, periodic)
	case metricWatched:
		chart, err = watchedHandlers.call(ctx, c, in.Type, periodic)
	default:
		// Trakt's popularity ranking has no period: refuse one rather than
		// ignore it, so the assistant learns the chart is not period-based.
		if in.Period != "" {
			return PopularChart{}, invalidArgument(fieldPeriod)
		}

		chart, err = popularHandlers.call(ctx, c, in.Type, in.PageArgs)
	}

	if err != nil {
		return PopularChart{}, err
	}

	return PopularChart{Type: chart.Type, Metric: metric, Item: chart.Item}, nil
}

func listAnticipated(ctx context.Context, c *trakt.UserClient, in ListRankingArgs) (Typed, error) {
	return anticipatedHandlers.call(ctx, c, in.Type, in.PageArgs)
}
