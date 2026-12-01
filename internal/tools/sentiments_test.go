package tools

import (
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

const (
	toolGetSentiments = "get_sentiments"

	sentimentsBody = `{"good":[{"sentiment":"Great acting","comment_ids":[11,12]},{"sentiment":"Stunning visuals","comment_ids":[13]}],` +
		`"bad":[{"sentiment":"Slow pacing","comment_ids":[14]}],"comment_count":42,"analyzed_at":"2024-05-01T10:00:00.000Z"}`
	sentimentsEmptyBody = `{"good":[],"bad":[],"comment_count":0,"analyzed_at":"2024-05-01T10:00:00.000Z"}`
)

// sentimentsWant is what sentimentsBody must produce.
var sentimentsWant = Sentiments{
	Good:         []Sentiment{{Sentiment: "Great acting", CommentIDs: []int{11, 12}}, {Sentiment: "Stunning visuals", CommentIDs: []int{13}}},
	Bad:          []Sentiment{{Sentiment: "Slow pacing", CommentIDs: []int{14}}},
	CommentCount: 42,
	AnalyzedAt:   "2024-05-01T10:00:00.000Z",
}

// sentimentTarget is one type of get_sentiments with its arguments and route.
type sentimentTarget struct {
	typ   string
	args  map[string]any
	route string
}

func sentimentTargets() []sentimentTarget {
	return []sentimentTarget{
		{typeMovie, movieItem(testMovieSlug), movieRoute("/sentiments")},
		{typeShow, showItem(testShowSlug), showExtraRoute("/sentiments")},
	}
}

// TestGetSentimentsMapsBothTypes requires each type to reach its own Trakt
// endpoint in one call and to map the answer.
func TestGetSentimentsMapsBothTypes(t *testing.T) {
	t.Parallel()

	for _, tg := range sentimentTargets() {
		t.Run(tg.typ, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			h.trakt.respond(tg.route, http.StatusOK, sentimentsBody, nil)

			var out Sentiments

			h.ok(toolGetSentiments, tg.args, &out)

			if !reflect.DeepEqual(out, sentimentsWant) {
				t.Errorf("sentiments = %+v, want %+v", out, sentimentsWant)
			}

			if got := len(h.trakt.seen()); got != 1 {
				t.Errorf("Trakt requests = %d, want 1", got)
			}
		})
	}
}

// TestGetSentimentsEmptyListsAreArrays requires an empty, null or missing
// list to come out as an empty array, never null.
func TestGetSentimentsEmptyListsAreArrays(t *testing.T) {
	t.Parallel()

	for name, body := range map[string]string{
		"empty lists":   sentimentsEmptyBody,
		"null lists":    `{"good":null,"bad":null,"comment_count":0}`,
		"empty object":  `{}`,
		"null body":     `null`,
		"missing ids":   `{"good":[{"sentiment":"Fun"}],"bad":[]}`,
		"null ids":      `{"good":[{"sentiment":"Fun","comment_ids":null}],"bad":[]}`,
		"empty phrases": `{"good":[{"sentiment":"  ","comment_ids":[1]}],"bad":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			h.trakt.respond(movieRoute("/sentiments"), http.StatusOK, body, nil)

			var out map[string]any

			h.ok(toolGetSentiments, movieItem(testMovieSlug), &out)

			for _, key := range []string{"good", "bad"} {
				list, ok := out[key].([]any)
				if !ok {
					t.Fatalf("%s = %v, want an array", key, out[key])
				}

				for _, item := range list {
					if ids, ok := item.(map[string]any)["comment_ids"].([]any); !ok || ids == nil {
						t.Errorf("%s item = %v, want comment_ids as an array", key, item)
					}
				}
			}
		})
	}
}

// TestGetSentimentsArguments requires a type or an id the tool does not
// accept to fail before any Trakt call.
func TestGetSentimentsArguments(t *testing.T) {
	t.Parallel()

	var cases []argCase

	for _, typ := range []string{typeSeason, typeEpisode, "", typeUpperCase, typeUpperCaseShow, itemPerson} {
		cases = append(cases, argCase{name: "type " + typ, tool: toolGetSentiments, args: merge(movieItem(testMovieSlug), typeArg(typ)), wantErr: invalid(fieldType)})
	}

	cases = append(cases,
		argCase{name: "movie with a season", tool: toolGetSentiments, args: merge(movieItem(testMovieSlug), map[string]any{fieldSeason: 1}), wantErr: undeclared(fieldSeason)},
		argCase{name: "show with episode", tool: toolGetSentiments, args: merge(showItem(testShowSlug), map[string]any{fieldEpisode: 1}), wantErr: undeclared(fieldEpisode)},
		argCase{name: "movie id empty", tool: toolGetSentiments, args: movieItem(""), wantErr: invalid(fieldID)},
		argCase{name: "id traversal", tool: toolGetSentiments, args: showItem(traversalID), wantErr: invalid(fieldID)},
		argCase{name: "id person imdb", tool: toolGetSentiments, args: movieItem(personIMDb), wantErr: invalid(fieldID)},
		argCase{name: "movie id with capitals", tool: toolGetSentiments, args: movieItem("The-Matrix"), wantErr: invalid(fieldID)},
		argCase{name: "movie id numeric trakt", tool: toolGetSentiments, args: movieItem("481"), route: "GET /movies/481/sentiments", body: sentimentsEmptyBody},
		argCase{name: "id imdb", tool: toolGetSentiments, args: showItem(testShowIMDb), route: "GET /shows/tt0903747/sentiments", body: sentimentsEmptyBody},
	)

	runArgCases(t, cases)
}

// TestGetSentimentsTraktFailures covers every failure kind and a malformed
// body, for both types.
func TestGetSentimentsTraktFailures(t *testing.T) {
	t.Parallel()

	var tools []failureTool

	for _, tg := range sentimentTargets() {
		tools = append(tools, failureTool{tool: toolGetSentiments, args: tg.args, route: tg.route, reads: true})
	}

	runTraktFailureMatrix(t, tools)
}

// TestGetSentimentsTextIsBounded requires third-party text and lists to be
// cut, and an empty phrase to be dropped.
func TestGetSentimentsTextIsBounded(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("é", 5*maxSentimentRunes)

	var many, ids []string

	for i := range maxSentimentsPerList + 5 {
		many = append(many, `{"sentiment":"s`+strconv.Itoa(i)+`","comment_ids":[1]}`)
	}

	for i := range maxSentimentCommentIDs + 5 {
		ids = append(ids, strconv.Itoa(i))
	}

	h := newHarness(t)
	h.trakt.respond(movieRoute("/sentiments"), http.StatusOK,
		`{"good":[{"sentiment":"`+long+`","comment_ids":[`+strings.Join(ids, ",")+`]},{"sentiment":"","comment_ids":[1]}],`+
			`"bad":[`+strings.Join(many, ",")+`],"comment_count":1,"analyzed_at":"`+long+`"}`, nil)

	var out Sentiments

	h.ok(toolGetSentiments, movieItem(testMovieSlug), &out)

	if len(out.Good) != 1 {
		t.Fatalf("good = %d items, want the empty phrase dropped", len(out.Good))
	}

	if n := len([]rune(out.Good[0].Sentiment)); n > maxSentimentRunes {
		t.Errorf("sentiment has %d runes, want at most %d", n, maxSentimentRunes)
	}

	if n := len(out.Good[0].CommentIDs); n != maxSentimentCommentIDs {
		t.Errorf("comment ids = %d, want the cap %d", n, maxSentimentCommentIDs)
	}

	if n := len(out.Bad); n != maxSentimentsPerList {
		t.Errorf("bad = %d items, want the cap %d", n, maxSentimentsPerList)
	}

	if n := len([]rune(out.AnalyzedAt)); n > maxTimestampRunes {
		t.Errorf("analyzed_at has %d runes, want at most %d", n, maxTimestampRunes)
	}
}

// TestGetSentimentsWarnsAboutUntrustedText requires the description to carry
// the untrusted-text note.
func TestGetSentimentsWarnsAboutUntrustedText(t *testing.T) {
	t.Parallel()

	for _, spec := range NewServer(offlineDeps()).Specs() {
		if spec.Name == toolGetSentiments {
			if !strings.Contains(spec.Description, untrustedNote) {
				t.Error("get_sentiments description lacks untrustedNote")
			}

			return
		}
	}

	t.Error("get_sentiments is not registered")
}
