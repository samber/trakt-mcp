package tools

import (
	"context"

	"github.com/samber/trakt-mcp/internal/trakt"
)

// itemFetchers holds the handler of each media type for a tool whose result
// has the same shape for every type. A type left without a handler is not
// accepted by the tool.
type itemFetchers[T any] struct {
	movie   func(context.Context, *trakt.UserClient, MovieRef) (T, error)
	show    func(context.Context, *trakt.UserClient, ShowRef) (T, error)
	season  func(context.Context, *trakt.UserClient, SeasonRef) (T, error)
	episode func(context.Context, *trakt.UserClient, EpisodeRef) (T, error)
}

// allowed lists the types f has a handler for.
func (f itemFetchers[T]) allowed() []string {
	var types []string

	for _, h := range []struct {
		typ string
		set bool
	}{
		{typ: typeMovie, set: f.movie != nil},
		{typ: typeShow, set: f.show != nil},
		{typ: typeSeason, set: f.season != nil},
		{typ: typeEpisode, set: f.episode != nil},
	} {
		if h.set {
			types = append(types, h.typ)
		}
	}

	return types
}

// fetch validates ref against the types f has a handler for, then calls the
// handler of its type.
func (f itemFetchers[T]) fetch(ctx context.Context, c *trakt.UserClient, ref ItemRef) (T, error) {
	if err := ref.check(f.allowed()...); err != nil {
		var zero T

		return zero, err
	}

	switch ref.Type {
	case typeMovie:
		return f.movie(ctx, c, ref.movieRef())
	case typeShow:
		return f.show(ctx, c, ref.showRef())
	case typeSeason:
		return f.season(ctx, c, ref.seasonRef())
	default:
		return f.episode(ctx, c, ref.episodeRef())
	}
}

var (
	ratingFetchers = itemFetchers[Rating]{fetchMovieRatings, fetchShowRatings, fetchSeasonRatings, fetchEpisodeRatings}
	statsFetchers  = itemFetchers[Stats]{fetchMovieStats, fetchShowStats, fetchSeasonStats, fetchEpisodeStats}
)

// itemTypesNote explains the type, id, season and episode arguments in the
// description of every tool taking an ItemRef of any type.
const itemTypesNote = "type is movie, show (a TV show), season (a TV show season; needs season, 0 is the specials) " +
	"or episode (a TV show episode; needs season and episode). id is the movie's or the TV show's id."

func registerItemInfoTools(s *Server) {
	Register(s, Spec{
		Name: "get_ratings", Title: "Get ratings", Access: Read,
		Description: "Get a movie's, TV show's, TV show season's or TV show episode's average rating, vote count and " +
			"the number of votes for each rating from 1 to 10, over every Trakt user. The user's own ratings are in list_user_ratings. " + itemTypesNote,
	}, getRatings)
	Register(s, Spec{
		Name: "get_stats", Title: "Get stats", Access: Read,
		Description: "Get a movie's, TV show's, TV show season's or TV show episode's counters: watchers, plays, " +
			"collectors, comments, lists and votes, over every Trakt user, not the user's own. The user's own totals are in get_user_stats. " + itemTypesNote,
	}, getStats)
}

func getRatings(ctx context.Context, c *trakt.UserClient, in ItemRef) (Rating, error) {
	return ratingFetchers.fetch(ctx, c, in)
}

func getStats(ctx context.Context, c *trakt.UserClient, in ItemRef) (Stats, error) {
	return statsFetchers.fetch(ctx, c, in)
}
