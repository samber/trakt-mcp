package tools

import (
	"context"
	"io"
	"net/http"

	"golang.org/x/sync/errgroup"

	"github.com/samber/trakt-mcp/internal/trakt"
	"github.com/samber/trakt-mcp/internal/trakt/api"
)

// whatToWatchAll is the default type of what_to_watch: every section.
const whatToWatchAll = "all"

// whatToWatchTypes are the type values what_to_watch accepts.
var whatToWatchTypes = []string{itemMovie, itemShow, whatToWatchAll}

// RecommendationArgs are the arguments of the movie and TV show
// recommendation fetchers. Trakt does not paginate recommendations: one
// request returns up to limit items, so there is no page argument.
type RecommendationArgs struct {
	Limit             int   `json:"limit,omitempty"              jsonschema:"number of items per section, 1 to 100 (default 10)"`
	IgnoreCollected   *bool `json:"ignore_collected,omitempty"   jsonschema:"leave out recommended items already in the user's collection (Trakt's default is false)"`
	IgnoreWatchlisted *bool `json:"ignore_watchlisted,omitempty" jsonschema:"leave out recommended items already on the user's watchlist (Trakt's default is false)"`
}

// WhatToWatchArgs are the arguments of what_to_watch.
type WhatToWatchArgs struct {
	Type string `json:"type,omitempty" jsonschema:"movie, show (a TV show) or all (default all)"`
	RecommendationArgs
}

// traktCalls is the number of Trakt calls the type asks for: one per
// section. An invalid type costs one token; the handler refuses it.
func (a WhatToWatchArgs) traktCalls() int {
	switch a.Type {
	case itemMovie:
		return 1
	case itemShow:
		return 2
	case "", whatToWatchAll:
		return 3
	}

	return 1
}

// WhatToWatch holds the sections what_to_watch fetched; a section the type
// did not ask for is absent.
type WhatToWatch struct {
	Type   string                `json:"type"              jsonschema:"movie, show or all, as resolved from the argument"`
	Movies *Listing[Movie]       `json:"movies,omitempty"  jsonschema:"movies Trakt recommends to the user"`
	Shows  *Listing[Show]        `json:"shows,omitempty"   jsonschema:"TV shows Trakt recommends to the user"`
	UpNext *Listing[UpNextEntry] `json:"up_next,omitempty" jsonschema:"TV shows the user is watching, each with the next episode to watch"`
}

func (w WhatToWatch) resultCount() int {
	n := 0
	if w.Movies != nil {
		n += len(w.Movies.Items)
	}

	if w.Shows != nil {
		n += len(w.Shows.Items)
	}

	if w.UpNext != nil {
		n += len(w.UpNext.Items)
	}

	return n
}

// HideRecommendationResult confirms a hidden recommendation.
type HideRecommendationResult struct {
	Hidden bool   `json:"hidden"`
	Type   string `json:"type"   jsonschema:"movie or show"`
	ID     string `json:"id"     jsonschema:"the id as the caller sent it"`
}

func (HideRecommendationResult) resultCount() int { return 1 }

// UnhideRecommendationResult is the outcome of an unhide.
type UnhideRecommendationResult struct {
	Unhidden bool   `json:"unhidden" jsonschema:"false when the item was not hidden or Trakt did not find it"`
	Type     string `json:"type"     jsonschema:"movie or show"`
	ID       string `json:"id"       jsonschema:"the id as the caller sent it"`
}

func (UnhideRecommendationResult) resultCount() int { return 1 }

func registerRecommendationTools(s *Server) {
	Register(s, Spec{
		Name:  "what_to_watch",
		Title: "What to watch",
		Description: "Suggest what the user could watch next, in one call: the movies and TV shows Trakt recommends from " +
			"their watching history, and the TV shows they already started with the next episode of each (up next). " +
			"type picks the sections: movie returns movies; show returns recommended TV shows and up next; all (default) returns " +
			"all three. limit applies to each section (no page: each section is one list). ignore_collected and ignore_watchlisted " +
			"only filter the recommendations.",
		Access: Read,
	}, whatToWatch)
	Register(s, Spec{
		Name:        "hide_recommendation",
		Title:       "Hide recommendation",
		Description: "Hide one movie or TV show from the user's future recommendations; unhide_recommendation reverses it. " + movieShowTypesNote,
		Access:      Write,
	}, hideRecommendation)
	Register(s, Spec{
		Name:        "unhide_recommendation",
		Title:       "Unhide recommendation",
		Description: "Let a movie or TV show the user hid from recommendations be recommended again. " + movieShowTypesNote,
		Access:      Write,
	}, unhideRecommendation)
}

// hideFetchers and unhideFetchers hold the handler of each type that can be
// hidden from the recommendations.
var (
	hideFetchers   = itemFetchers[HideRecommendationResult]{movie: hideMovieRecommendation, show: hideShowRecommendation}
	unhideFetchers = itemFetchers[UnhideRecommendationResult]{movie: unhideMovieRecommendation, show: unhideShowRecommendation}
)

func hideRecommendation(ctx context.Context, c *trakt.UserClient, in TitleRef) (HideRecommendationResult, error) {
	return hideFetchers.fetch(ctx, c, in.itemRef())
}

func unhideRecommendation(ctx context.Context, c *trakt.UserClient, in TitleRef) (UnhideRecommendationResult, error) {
	return unhideFetchers.fetch(ctx, c, in.itemRef())
}

// whatToWatch validates the arguments, then fetches the sections type asks
// for in parallel. Any failure fails the whole call: the first error cancels
// the other requests, so the assistant never gets a partial answer it could
// read as "nothing to watch".
func whatToWatch(ctx context.Context, c *trakt.UserClient, in WhatToWatchArgs) (WhatToWatch, error) {
	typ, err := oneOf(fieldType, in.Type, whatToWatchAll, whatToWatchTypes)
	if err != nil {
		return WhatToWatch{}, err
	}

	// Validated once here, so no section fails on limit after others started.
	limit, err := recommendationLimit(in.Limit)
	if err != nil {
		return WhatToWatch{}, err
	}

	recs := in.RecommendationArgs
	recs.Limit = limit
	out := WhatToWatch{Type: typ}
	g, gctx := errgroup.WithContext(ctx)

	// Each goroutine writes its own field; g.Wait orders those writes before
	// the read below.
	if typ != itemShow {
		g.Go(func() error {
			l, err := fetchMovieRecommendations(gctx, c, recs)
			out.Movies = &l

			return err
		})
	}

	if typ != itemMovie {
		g.Go(func() error {
			l, err := fetchShowRecommendations(gctx, c, recs)
			out.Shows = &l

			return err
		})
		g.Go(func() error {
			l, err := fetchUpNextPage(gctx, c, limit)
			out.UpNext = &l

			return err
		})
	}

	if err := g.Wait(); err != nil {
		return WhatToWatch{}, err
	}

	return out, nil
}

// fetchUpNextPage fetches the first page of up next with Trakt's default
// order: exactly one Trakt call, as traktCalls charges. Trakt reports no
// totals for this list, so the page metadata is dropped.
func fetchUpNextPage(ctx context.Context, c *trakt.UserClient, limit int) (Listing[UpNextEntry], error) {
	first := 1

	l, err := fetchUpNext(ctx, c, UpNextArgs{PageArgs: PageArgs{Limit: limit, Page: &first}})
	l.Page = nil

	return capped(l, limit), err
}

// recommendationLimit validates limit with the same bounds as list tools.
func recommendationLimit(limit int) (int, error) {
	if limit == 0 {
		return defaultLimit, nil
	}

	if limit < 1 || limit > maxLimit {
		return 0, invalidArgument(fieldLimit)
	}

	return limit, nil
}

// capped keeps the first limit items: Trakt honours limit, but the tool
// must not return more than the caller asked for if it ever does not.
func capped[T any](l Listing[T], limit int) Listing[T] {
	if len(l.Items) > limit {
		l.Items = l.Items[:limit]
	}

	return l
}

// recommendations validates limit, makes the one Trakt call and trims the
// answer to at most limit items.
func recommendations[R, T any](in RecommendationArgs, trim func(R) T, call func(limit int) (*http.Response, error)) (Listing[T], error) {
	limit, err := recommendationLimit(in.Limit)
	if err != nil {
		return Listing[T]{}, err
	}

	out, err := fetchParsed(func() (*http.Response, error) { return call(limit) },
		func(body []byte) (Listing[T], error) { return unpaged(body, trim) })
	if err != nil {
		return Listing[T]{}, err
	}

	return capped(out, limit), nil
}

func fetchMovieRecommendations(ctx context.Context, c *trakt.UserClient, in RecommendationArgs) (Listing[Movie], error) {
	return recommendations(in, trimListMovie, func(limit int) (*http.Response, error) {
		return c.API().GetRecommendationsMoviesRecommend(ctx, &api.GetRecommendationsMoviesRecommendParams{
			Extended:          extendedFullPtr(),
			Limit:             limit,
			IgnoreCollected:   in.IgnoreCollected,
			IgnoreWatchlisted: in.IgnoreWatchlisted,
		})
	})
}

func fetchShowRecommendations(ctx context.Context, c *trakt.UserClient, in RecommendationArgs) (Listing[Show], error) {
	return recommendations(in, trimListShow, func(limit int) (*http.Response, error) {
		return c.API().GetRecommendationsShowsRecommend(ctx, &api.GetRecommendationsShowsRecommendParams{
			Extended:          extendedFullPtr(),
			Limit:             limit,
			IgnoreCollected:   in.IgnoreCollected,
			IgnoreWatchlisted: in.IgnoreWatchlisted,
		})
	})
}

func hideMovieRecommendation(ctx context.Context, c *trakt.UserClient, in MovieRef) (HideRecommendationResult, error) {
	id, err := in.path()
	if err != nil {
		return HideRecommendationResult{}, err
	}

	if _, err := readReply(func() (*http.Response, error) {
		return c.API().DeleteRecommendationsMoviesHide(ctx, id)
	}); err != nil {
		return HideRecommendationResult{}, err
	}

	return HideRecommendationResult{Hidden: true, Type: itemMovie, ID: id}, nil
}

func hideShowRecommendation(ctx context.Context, c *trakt.UserClient, in ShowRef) (HideRecommendationResult, error) {
	id, err := showPath(in.ShowID)
	if err != nil {
		return HideRecommendationResult{}, err
	}

	if _, err := readReply(func() (*http.Response, error) {
		return c.API().DeleteRecommendationsShowsHide(ctx, id)
	}); err != nil {
		return HideRecommendationResult{}, err
	}

	return HideRecommendationResult{Hidden: true, Type: itemShow, ID: id}, nil
}

func unhideMovieRecommendation(ctx context.Context, c *trakt.UserClient, in MovieRef) (UnhideRecommendationResult, error) {
	id, err := in.path()
	if err != nil {
		return UnhideRecommendationResult{}, err
	}

	return removeHiddenRecommendation(ctx, c, itemMovie, id)
}

func unhideShowRecommendation(ctx context.Context, c *trakt.UserClient, in ShowRef) (UnhideRecommendationResult, error) {
	id, err := showPath(in.ShowID)
	if err != nil {
		return UnhideRecommendationResult{}, err
	}

	return removeHiddenRecommendation(ctx, c, itemShow, id)
}

// removeHiddenRecommendation removes one validated item from the user's hidden
// recommendations, through the same sync body as the batch writes.
func removeHiddenRecommendation(ctx context.Context, c *trakt.UserClient, typ, id string) (UnhideRecommendationResult, error) {
	res, err := writeItems([]Item{{Type: typ, ID: ID(id)}}, func(body io.Reader) (*http.Response, error) {
		return c.API().PostUsersHiddenRemoveSectionWithBody(ctx, api.PostUsersHiddenRemoveSectionParamsSectionRecommendations, jsonContentType, body)
	})
	if err != nil {
		return UnhideRecommendationResult{}, err
	}

	return UnhideRecommendationResult{Unhidden: res.Deleted > 0, Type: typ, ID: id}, nil
}
