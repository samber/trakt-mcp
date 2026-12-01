package tools

import (
	"context"
	"net/http"

	"github.com/samber/trakt-mcp/internal/trakt"
)

const (
	// maxSentimentRunes bounds one sentiment phrase: Trakt derives it from
	// comments and it is a few words long, so a long value is hostile or
	// broken.
	maxSentimentRunes = 200
	// maxSentimentsPerList caps the good and the bad list: Trakt sends a
	// handful of each, and the cap keeps an unexpected flood out of the
	// model's context.
	maxSentimentsPerList = 50
	// maxSentimentCommentIDs caps the comment ids of one sentiment: they
	// point the assistant to evidence, a few are enough.
	maxSentimentCommentIDs = 20
	// maxTimestampRunes bounds an ISO 8601 timestamp; the longest form
	// (2024-01-31T20:00:00.000Z) has 24 characters.
	maxTimestampRunes = 32
)

// sentimentFetchers holds the handler of each type that has review
// sentiments.
var sentimentFetchers = itemFetchers[Sentiments]{movie: fetchMovieSentiments, show: fetchShowSentiments}

// Sentiment is one theme that users' comments praise or criticize.
type Sentiment struct {
	Sentiment  string `json:"sentiment"   jsonschema:"the theme, as a short phrase; text derived from user comments"`
	CommentIDs []int  `json:"comment_ids" jsonschema:"ids of comments about it, for get_comment"`
}

// Sentiments summarize what users' comments say about a movie or TV show.
type Sentiments struct {
	Good         []Sentiment `json:"good"`
	Bad          []Sentiment `json:"bad"`
	CommentCount int         `json:"comment_count" jsonschema:"number of comments analyzed"`
	AnalyzedAt   string      `json:"analyzed_at,omitempty"`
}

func (Sentiments) resultCount() int { return 1 }

type traktSentiment struct {
	Sentiment  string `json:"sentiment"`
	CommentIDs []int  `json:"comment_ids"`
}

type traktSentiments struct {
	Good         []traktSentiment `json:"good"`
	Bad          []traktSentiment `json:"bad"`
	CommentCount int              `json:"comment_count"`
	AnalyzedAt   string           `json:"analyzed_at"`
}

func registerSentimentTools(s *Server) {
	Register(s, Spec{
		Name: "get_sentiments", Title: "Get review sentiments", Access: Read,
		Description: "Get what users' comments praise (good) and criticize (bad) about a movie or a TV show, as short themes " +
			"with the ids of the comments behind each, how many comments were analyzed and when. " +
			"Pass a comment id to get_comment to read one. " + movieShowTypesNote + untrustedNote,
	}, getSentiments)
}

func getSentiments(ctx context.Context, c *trakt.UserClient, in TitleRef) (Sentiments, error) {
	return sentimentFetchers.fetch(ctx, c, in.itemRef())
}

func fetchMovieSentiments(ctx context.Context, c *trakt.UserClient, in MovieRef) (Sentiments, error) {
	id, err := in.path()
	if err != nil {
		return Sentiments{}, err
	}

	return fetchParsed(func() (*http.Response, error) {
		return c.API().GetMoviesSentiments(ctx, id)
	}, parseSentiments)
}

func fetchShowSentiments(ctx context.Context, c *trakt.UserClient, in ShowRef) (Sentiments, error) {
	id, err := in.path()
	if err != nil {
		return Sentiments{}, err
	}

	return fetchParsed(func() (*http.Response, error) {
		return c.API().GetShowsSentiments(ctx, id)
	}, parseSentiments)
}

func parseSentiments(body []byte) (Sentiments, error) {
	raw, err := decodeAs[traktSentiments](body)
	if err != nil {
		return Sentiments{}, err
	}

	return Sentiments{
		Good:         trimSentiments(raw.Good),
		Bad:          trimSentiments(raw.Bad),
		CommentCount: raw.CommentCount,
		AnalyzedAt:   boundText(raw.AnalyzedAt, maxTimestampRunes),
	}, nil
}

// trimSentiments bounds the list and each phrase, and drops an empty phrase.
// A null or missing list gives an empty, non-nil slice.
func trimSentiments(in []traktSentiment) []Sentiment {
	out := make([]Sentiment, 0, min(len(in), maxSentimentsPerList))

	for _, s := range in {
		if len(out) == maxSentimentsPerList {
			break
		}

		phrase := boundText(s.Sentiment, maxSentimentRunes)
		if phrase == "" {
			continue
		}

		ids := s.CommentIDs[:min(len(s.CommentIDs), maxSentimentCommentIDs)]
		if ids == nil {
			ids = []int{}
		}

		out = append(out, Sentiment{Sentiment: phrase, CommentIDs: ids})
	}

	return out
}
