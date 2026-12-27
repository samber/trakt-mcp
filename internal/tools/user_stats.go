package tools

// get_user_stats is disabled: Trakt answers /users/me/stats with zeros unless
// the account is Trakt VIP, and the maintainer's account is not VIP yet.
// Restore it by uncommenting this file, user_stats_test.go and the
// registerUserStatsTools line of catalog.go, naming get_user_stats again in
// server.go, item_info.go, README.md and site/src/data/site.ts, and moving
// the tool count test (TestRegistryHas74Tools) one up.

/*
import (
	"context"
	"net/http"

	"github.com/samber/trakt-mcp/internal/trakt"
	"github.com/samber/trakt-mcp/internal/trakt/api"
)

// vipRequiredMessage is the text of the VIP error get_user_stats raises
// itself; the registry maps the error by Kind, so the text never reaches the
// assistant.
const vipRequiredMessage = "Trakt VIP is required for the user's stats"

// UserStatsArgs are the arguments of get_user_stats: none, since it reads the
// connected user only.
type UserStatsArgs struct{}

// UserMediaStats are the counters of the user's movies or episodes.
type UserMediaStats struct {
	Plays     int `json:"plays"`
	Watched   int `json:"watched"   jsonschema:"distinct titles watched"`
	Minutes   int `json:"minutes"   jsonschema:"minutes watched"`
	Collected int `json:"collected"`
	Ratings   int `json:"ratings"`
	Comments  int `json:"comments"`
}

// UserShowStats are the counters of the user's TV shows. Trakt counts plays
// and minutes on episodes only.
type UserShowStats struct {
	Watched   int `json:"watched"`
	Collected int `json:"collected"`
	Ratings   int `json:"ratings"`
	Comments  int `json:"comments"`
}

// UserSeasonStats are the counters of the user's TV show seasons.
type UserSeasonStats struct {
	Ratings  int `json:"ratings"`
	Comments int `json:"comments"`
}

// UserNetworkStats are the user's social counters.
type UserNetworkStats struct {
	Friends   int `json:"friends"`
	Followers int `json:"followers"`
	Following int `json:"following"`
}

// UserRatingStats are the user's ratings: the total and how many of each
// score from 1 to 10.
type UserRatingStats struct {
	Total        int            `json:"total"`
	Distribution map[string]int `json:"distribution" jsonschema:"number of ratings for each score, keyed by the score 1 to 10"`
}

// UserStats are the connected user's own Trakt totals.
type UserStats struct {
	Movies   UserMediaStats   `json:"movies"`
	Shows    UserShowStats    `json:"shows"`
	Seasons  UserSeasonStats  `json:"seasons"`
	Episodes UserMediaStats   `json:"episodes"`
	Network  UserNetworkStats `json:"network"`
	Ratings  UserRatingStats  `json:"ratings"`
}

func (UserStats) resultCount() int { return 1 }

// isZero reports whether every counter is 0, which is how Trakt answers a
// non-VIP account.
func (s UserStats) isZero() bool {
	if s.Ratings.Total != 0 {
		return false
	}

	for _, n := range s.Ratings.Distribution {
		if n != 0 {
			return false
		}
	}

	return s.Movies == UserMediaStats{} && s.Shows == UserShowStats{} && s.Seasons == UserSeasonStats{} &&
		s.Episodes == UserMediaStats{} && s.Network == UserNetworkStats{}
}

func registerUserStatsTools(s *Server) {
	Register(s, Spec{
		Name: "get_user_stats", Title: "Get my stats", Access: Read,
		Description: "Get the user's own Trakt totals: movies, TV shows, seasons and episodes watched, plays, minutes watched, " +
			"collected, ratings and comments, the friends, followers and following counts, and the ratings total with how many " +
			"of each score from 1 to 10. Use it for \"how many hours have I watched\" or \"how many movies did I rate\". " +
			"Needs Trakt VIP; without it the tool fails. Counters of one movie or TV show over every Trakt user are in get_stats.",
	}, getUserStats)
}

// getUserStats reads /users/me/stats. Trakt answers 200 with every count at 0
// for a non-VIP account, so an all-zero answer is checked against the user's
// VIP flag: a VIP user with no activity gets the zeros, a non-VIP user gets
// the VIP error. A non-empty answer costs one Trakt call.
func getUserStats(ctx context.Context, c *trakt.UserClient, _ UserStatsArgs) (UserStats, error) {
	stats, err := fetchParsed(func() (*http.Response, error) {
		return c.API().GetUsersStats(ctx, userMe)
	}, parseUserStats)
	if err != nil {
		return UserStats{}, err
	}

	if !stats.isZero() {
		return stats, nil
	}

	vip, err := fetchParsed(func() (*http.Response, error) {
		return c.API().GetUsersSettings(ctx, &api.GetUsersSettingsParams{})
	}, parseVIP)
	if err != nil {
		return UserStats{}, err
	}

	if !vip {
		return UserStats{}, &trakt.Error{Status: http.StatusUpgradeRequired, Kind: trakt.KindVIPRequired, Message: vipRequiredMessage}
	}

	return stats, nil
}

type traktUserStats struct {
	Movies   UserMediaStats   `json:"movies"`
	Shows    UserShowStats    `json:"shows"`
	Seasons  UserSeasonStats  `json:"seasons"`
	Episodes UserMediaStats   `json:"episodes"`
	Network  UserNetworkStats `json:"network"`
	Ratings  struct {
		Total int `json:"total"`
		// Trakt sends the counts as numbers; a map keeps any score key it
		// might add or omit.
		Distribution map[string]int `json:"distribution"`
	} `json:"ratings"`
}

func parseUserStats(body []byte) (UserStats, error) {
	raw, err := decodeAs[traktUserStats](body)
	if err != nil {
		return UserStats{}, err
	}

	dist := raw.Ratings.Distribution
	if dist == nil {
		dist = map[string]int{}
	}

	return UserStats{
		Movies: raw.Movies, Shows: raw.Shows, Seasons: raw.Seasons, Episodes: raw.Episodes, Network: raw.Network,
		Ratings: UserRatingStats{Total: raw.Ratings.Total, Distribution: dist},
	}, nil
}

// parseVIP reads the VIP flag of a /users/settings body. Only the user object
// is decoded: the settings answer holds many preferences this tool ignores.
func parseVIP(body []byte) (bool, error) {
	settings, err := decodeAs[struct {
		User struct {
			VIP bool `json:"vip"`
		} `json:"user"`
	}](body)

	return settings.User.VIP, err
}
*/
