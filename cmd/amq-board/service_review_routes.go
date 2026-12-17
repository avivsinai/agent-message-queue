package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/board/source"
)

type reviewRouteStatus struct {
	Repository   string  `json:"repository"`
	Route        string  `json:"route"`
	WatchSession *string `json:"watch_session,omitempty"`
	State        string  `json:"state"`
	Detail       string  `json:"detail"`
	Fix          string  `json:"fix,omitempty"`
	Eligibility  string  `json:"eligibility"`
}

// Inspect the requested project's local repository scope. The installed
// watch may belong to a different directory even when it shares the store.
func inspectReviewRoutes(dir string, st serviceState, session string, sessionKnown bool) []reviewRouteStatus {
	cfg, warnings := loadConfig(dir)
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, "amq-board: config:", w)
	}
	routes := []reviewRouteStatus{}
	if len(cfg.Board.ReviewRoutes) == 0 {
		return routes
	}
	gh := source.GitHub{Repos: cfg.GitHubRepos}
	for _, repo := range gh.RepoSet(context.Background(), loginBoardEnv(dir)) {
		route := cfg.Board.ReviewRoutes[repo]
		if route == "" {
			continue
		}
		target, reviewer, _ := strings.Cut(route, "/")
		row := reviewRouteStatus{
			Repository: repo, Route: route,
			Eligibility: "Initial contributor review requires a PR older than one hour. A new head after a prior review can qualify earlier.",
		}
		if sessionKnown {
			row.WatchSession = &session
		}
		switch {
		case !cfg.SourceGitHub:
			row.State, row.Detail = "github_disabled", "The project's GitHub source is disabled."
		case st.requestedStoreDigest == "":
			row.State, row.Detail = "store_unverified", "The current project's board store could not be verified. External notifier unverified."
		case st.State == "missing":
			row.State, row.Detail = "missing", "No managed watch. External notifier unverified."
		case st.StoreDigest != st.requestedStoreDigest:
			row.State, row.Detail = "other_store", "The installed watch belongs to another board store. External notifier unverified."
		case st.Dir != dir:
			row.State, row.Detail = "other_directory", "The watch runs from a different project directory. Its repository coverage is unverified."
		case st.State != "current":
			row.State, row.Detail = "stale", "The installed unit differs from the current service definition."
		case !st.Running:
			row.State, row.Detail = "stopped", "The installed watch is stopped."
		case st.Notify == "" || st.As == "":
			row.State, row.Detail = "publish_only", "The watch publishes without notices."
		case !sessionKnown:
			row.State, row.Detail = "session_unverified", "The watch's login session could not be resolved."
		case session != target:
			row.State, row.Detail = "wrong_session", "The watch sends notices in a different session."
		case st.As == reviewer:
			row.State, row.Detail = "observer_is_reviewer", "The observer cannot send a review request to itself."
		default:
			row.State, row.Detail = "notifying", "The managed watch is running with notices enabled in the configured session."
		}
		if row.State == "stale" && st.Fix == "amq-board service restart" {
			row.Detail, row.Fix = st.Reason, st.Fix
		} else {
			switch row.State {
			case "missing", "stopped", "stale", "publish_only", "wrong_session", "observer_is_reviewer", "other_store":
				row.Fix = "amq-board service install --session " + target + " --notify LEAD --as OBSERVER"
			}
		}
		routes = append(routes, row)
	}
	return routes
}
