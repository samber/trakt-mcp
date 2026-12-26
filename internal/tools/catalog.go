package tools

// catalog lists the tool groups NewServer registers, in order. Each group
// is one function calling Register once per tool; a new group is one more
// line here, and the registry tests pick it up without changes.
var catalog = []func(*Server){
	registerRankingTools,
	registerMovieCatalogTools,
	registerPeopleTools,
	registerCommentTools,
	registerShowTools,
	registerSeasonTools,
	registerHistoryTools,
	registerWatchlistTools,
	registerCollectionTools,
	registerRatingTools,
	registerCheckinTools,
	registerRecommendationTools,
	registerSmartListTools,
	registerCalendarTools,
	// registerWatchNowTools, // get_watchnow and list_watchnow_sources get 403 from Trakt (Limited Access): disabled, see watchnow.go
	registerSearchExtraTools,
	registerMovieExtraTools,
	registerShowExtraTools,
	registerListTools,
	registerListWriteTools,
	registerWatchlistEditTools,
	registerNoteTools,
	registerProgressTools,
	registerFavoriteTools,
	registerUpNextTools,
	registerSummaryTools,
	// registerUserStatsTools, // get_user_stats needs Trakt VIP: disabled, see user_stats.go
	registerSentimentTools,
	registerItemInfoTools,
	registerItemExtraTools,
	registerMovieShowTools,
}
