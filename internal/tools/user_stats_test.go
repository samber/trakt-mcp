package tools

// get_user_stats is disabled: Trakt answers /users/me/stats with zeros unless
// the account is Trakt VIP, and the maintainer's account is not VIP yet.
// Restore it by uncommenting this file, user_stats_test.go and the
// registerUserStatsTools line of catalog.go, naming get_user_stats again in
// server.go, item_info.go, README.md and site/src/data/site.ts, and moving
// TestRegistryHas78Tools back to 79.

/*
import (
	"net/http"
	"reflect"
	"strings"
	"testing"
)

const (
	toolGetUserStats = "get_user_stats"

	routeUserStats    = "GET /users/me/stats"
	routeUserSettings = "GET /users/settings"

	// statsWithData is the answer for a VIP user with activity.
	statsWithData = `{"movies":{"plays":11,"watched":10,"minutes":1200,"collected":3,"ratings":4,"comments":2},` +
		`"shows":{"watched":5,"collected":2,"ratings":3,"comments":1},"seasons":{"ratings":6,"comments":7},` +
		`"episodes":{"plays":80,"watched":70,"minutes":3000,"collected":9,"ratings":8,"comments":5},` +
		`"network":{"friends":1,"followers":2,"following":3},` +
		`"ratings":{"total":12,"distribution":{"1":0,"2":1,"3":0,"4":0,"5":2,"6":0,"7":3,"8":4,"9":1,"10":1}}}`
	// statsAllZero is what Trakt sends a non-VIP account, and a VIP one with
	// no activity.
	statsAllZero = `{"movies":{"plays":0,"watched":0,"minutes":0,"collected":0,"ratings":0,"comments":0},` +
		`"shows":{"watched":0,"collected":0,"ratings":0,"comments":0},"seasons":{"ratings":0,"comments":0},` +
		`"episodes":{"plays":0,"watched":0,"minutes":0,"collected":0,"ratings":0,"comments":0},` +
		`"network":{"friends":0,"followers":0,"following":0},` +
		`"ratings":{"total":0,"distribution":{"1":0,"2":0,"3":0,"4":0,"5":0,"6":0,"7":0,"8":0,"9":0,"10":0}}}`

	settingsVIP    = `{"user":{"vip":true,"ids":{"slug":"sean"}}}`
	settingsNotVIP = `{"user":{"vip":false,"ids":{"slug":"sean"}}}`
)

// TestGetUserStatsVIPWithDataMakesOneCall requires a non-empty answer to be
// returned after one Trakt call, with every counter mapped.
func TestGetUserStatsVIPWithDataMakesOneCall(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.trakt.respond(routeUserStats, http.StatusOK, statsWithData, nil)

	var out UserStats

	h.ok(toolGetUserStats, map[string]any{}, &out)

	if got := len(h.trakt.seen()); got != 1 {
		t.Errorf("Trakt requests = %d, want 1", got)
	}

	want := UserStats{
		Movies:   UserMediaStats{Plays: 11, Watched: 10, Minutes: 1200, Collected: 3, Ratings: 4, Comments: 2},
		Shows:    UserShowStats{Watched: 5, Collected: 2, Ratings: 3, Comments: 1},
		Seasons:  UserSeasonStats{Ratings: 6, Comments: 7},
		Episodes: UserMediaStats{Plays: 80, Watched: 70, Minutes: 3000, Collected: 9, Ratings: 8, Comments: 5},
		Network:  UserNetworkStats{Friends: 1, Followers: 2, Following: 3},
		Ratings: UserRatingStats{Total: 12, Distribution: map[string]int{
			"1": 0, "2": 1, "3": 0, "4": 0, "5": 2, "6": 0, "7": 3, "8": 4, "9": 1, "10": 1,
		}},
	}

	if !reflect.DeepEqual(out, want) {
		t.Errorf("stats = %+v, want %+v", out, want)
	}
}

// TestGetUserStatsAllZeroChecksVIP requires an all-zero answer to be checked
// against the user's VIP flag: a non-VIP user gets the VIP error, a VIP user
// with no activity gets the zeros.
func TestGetUserStatsAllZeroChecksVIP(t *testing.T) {
	t.Parallel()

	t.Run("non VIP", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		h.trakt.respond(routeUserStats, http.StatusOK, statsAllZero, nil)
		h.trakt.respond(routeUserSettings, http.StatusOK, settingsNotVIP, nil)
		h.fail(toolGetUserStats, map[string]any{}, msgVIPRequired)

		if got := len(h.trakt.seen()); got != 2 {
			t.Errorf("Trakt requests = %d, want 2", got)
		}
	})

	t.Run("VIP without activity", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		h.trakt.respond(routeUserStats, http.StatusOK, statsAllZero, nil)
		h.trakt.respond(routeUserSettings, http.StatusOK, settingsVIP, nil)

		var out UserStats

		h.ok(toolGetUserStats, map[string]any{}, &out)

		if got := len(h.trakt.seen()); got != 2 {
			t.Errorf("Trakt requests = %d, want 2", got)
		}

		if !out.isZero() || len(out.Ratings.Distribution) != 10 {
			t.Errorf("stats = %+v, want the zeros Trakt sent", out)
		}
	})

	t.Run("empty object", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		h.trakt.respond(routeUserStats, http.StatusOK, `{}`, nil)
		h.trakt.respond(routeUserSettings, http.StatusOK, settingsVIP, nil)

		var out map[string]any

		h.ok(toolGetUserStats, map[string]any{}, &out)

		// A missing distribution is an empty object, never null.
		ratings, _ := out["ratings"].(map[string]any)
		if dist, ok := ratings["distribution"].(map[string]any); !ok || len(dist) != 0 {
			t.Errorf("ratings = %v, want an empty distribution object", out["ratings"])
		}
	})

	t.Run("settings without user is not VIP", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		h.trakt.respond(routeUserStats, http.StatusOK, statsAllZero, nil)
		h.trakt.respond(routeUserSettings, http.StatusOK, `{}`, nil)
		h.fail(toolGetUserStats, map[string]any{}, msgVIPRequired)
	})
}

// TestGetUserStatsOneCounterSkipsTheVIPCheck pivots on a single non-zero
// counter, of every group: any of them proves the answer is real, so the
// settings call is not made.
func TestGetUserStatsOneCounterSkipsTheVIPCheck(t *testing.T) {
	t.Parallel()

	for name, body := range map[string]string{
		"movie play":    strings.Replace(statsAllZero, `"movies":{"plays":0`, `"movies":{"plays":1`, 1),
		"show comment":  strings.Replace(statsAllZero, `"shows":{"watched":0,"collected":0,"ratings":0,"comments":0}`, `"shows":{"watched":0,"collected":0,"ratings":0,"comments":1}`, 1),
		"season rating": strings.Replace(statsAllZero, `"seasons":{"ratings":0`, `"seasons":{"ratings":1`, 1),
		"episode min":   strings.Replace(statsAllZero, `"episodes":{"plays":0,"watched":0,"minutes":0`, `"episodes":{"plays":0,"watched":0,"minutes":1`, 1),
		"follower":      strings.Replace(statsAllZero, `"followers":0`, `"followers":1`, 1),
		"ratings total": strings.Replace(statsAllZero, `"total":0`, `"total":1`, 1),
		"one score":     strings.Replace(statsAllZero, `"10":0`, `"10":1`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if body == statsAllZero {
				t.Fatal("fixture was not changed")
			}

			h := newHarness(t)
			h.trakt.respond(routeUserStats, http.StatusOK, body, nil)

			var out UserStats

			h.ok(toolGetUserStats, map[string]any{}, &out)

			if got := len(h.trakt.seen()); got != 1 {
				t.Errorf("Trakt requests = %d, want 1", got)
			}
		})
	}
}

// TestGetUserStatsSettingsFailure requires a failing settings call to fail
// the tool with the matching error, never to return the zeros.
func TestGetUserStatsSettingsFailure(t *testing.T) {
	t.Parallel()

	for _, f := range upstreamFailures(`[1]`) {
		t.Run(f.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, withOnlyTools(toolGetUserStats))
			h.trakt.respond(routeUserStats, http.StatusOK, statsAllZero, nil)
			h.trakt.respond(routeUserSettings, f.status, f.body, nil)
			h.fail(toolGetUserStats, map[string]any{}, f.want)

			if strings.Contains(h.logs.String(), injectionMarker) {
				t.Error("Trakt's message reached the logs")
			}
		})
	}
}

// TestGetUserStatsTraktFailures covers every failure kind of the stats call,
// including the account limit, locked and VIP statuses.
func TestGetUserStatsTraktFailures(t *testing.T) {
	t.Parallel()

	runTraktFailureMatrix(t, []failureTool{{tool: toolGetUserStats, args: map[string]any{}, route: routeUserStats, reads: true}})
}

// TestGetUserStatsRefusesArguments requires an argument to be refused: the
// tool reads the connected user only.
func TestGetUserStatsRefusesArguments(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	res := h.call(toolGetUserStats, map[string]any{"id": "someone-else"})

	if !res.IsError || !strings.Contains(resultText(res), "unexpected additional properties") {
		t.Errorf("result = %v %q, want a schema rejection", res.IsError, resultText(res))
	}

	if got := len(h.trakt.seen()); got != 0 {
		t.Errorf("Trakt requests = %d, want 0", got)
	}
}
*/
