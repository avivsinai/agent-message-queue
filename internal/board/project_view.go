package board

import (
	"fmt"
	"net/url"
	"strings"
)

// Project statuses and piece labels are validated ASCII enums.
func projectStateLabel(state string) string {
	if state == "" {
		return "Not recorded"
	}
	return strings.ToUpper(state[:1]) + state[1:]
}

func projectPageFields(p *ProjectSet) *ProjectSet {
	if p == nil {
		return emptyProjectSet("refused", "not_loaded")
	}
	return p
}

func projectTitle(project ProjectRecord) string {
	if project.Title != "" {
		return project.Title
	}
	return project.Key
}

func projectSetWhy(set *ProjectSet) string {
	if set == nil || len(set.ErrorCodes) == 0 {
		return "The project records cannot be read."
	}
	return "The project records cannot be read (" + strings.Join(set.ErrorCodes, ", ") + ")."
}

func projectPieceSummary(project ProjectRecord) string {
	done := 0
	for _, piece := range project.Pieces {
		if piece.State == "done" {
			done++
		}
	}
	summary := "No pieces yet"
	if len(project.Pieces) > 0 {
		summary = fmt.Sprintf("%d of %d pieces done", done, len(project.Pieces))
	}
	if project.Status != "" && project.Status != "active" {
		summary = projectStateLabel(project.Status) + ". " + summary
	}
	return summary
}

func projectAreaMeta(area ProjectArea) string {
	repo, lane := "no repo", "no lane"
	if area.Repo != nil && *area.Repo != "" {
		repo = "repo " + *area.Repo
	}
	if area.Lane != nil && *area.Lane != "" {
		lane = "lane " + *area.Lane
	}
	return repo + " · " + lane
}

func projectPieceNote(piece ProjectPiece) string {
	if piece.State != "not_started" {
		return projectStateLabels()[piece.State]
	}
	ids := make([]string, 0, len(piece.Waits))
	for _, wait := range piece.Waits {
		if wait.Kind == "piece" {
			ids = append(ids, "#"+wait.ID)
		} else {
			ids = append(ids, wait.ID)
		}
	}
	if len(ids) > 0 {
		return "waits on " + strings.Join(ids, ", ")
	}
	return projectStateLabels()[piece.State]
}

func indexProjectTeams(teams []ProjectTeam) map[string][]ProjectTeam {
	byRepo := make(map[string][]ProjectTeam)
	for _, team := range teams {
		byRepo[team.RepoKey] = append(byRepo[team.RepoKey], team)
	}
	return byRepo
}

func projectTeamsIn(set *ProjectSet, repo string) []ProjectTeam {
	if set == nil || !set.TeamsRecorded || repo == "" {
		return nil
	}
	byRepo := set.teamsByRepo
	if byRepo == nil {
		byRepo = indexProjectTeams(set.Teams)
	}
	return append([]ProjectTeam(nil), byRepo[repo]...)
}

// projectOtherTeams distinguishes unavailable team or area data from a
// recorded empty result. Unregistered repos intentionally remain outside.
func projectOtherTeams(set *ProjectSet) ([]ProjectTeam, bool) {
	if set == nil || !set.TeamsRecorded {
		return []ProjectTeam{}, false
	}
	repos := make(map[string]bool)
	for _, project := range set.Projects {
		if project.ErrorCode != "" {
			return []ProjectTeam{}, false
		}
		for _, area := range project.Areas {
			if area.Repo != nil && *area.Repo != "" {
				repos[*area.Repo] = true
			}
		}
	}
	out := []ProjectTeam{}
	for _, team := range set.Teams {
		if !repos[team.RepoKey] {
			out = append(out, team)
		}
	}
	return out, true
}

func projectOtherTeamsUnknown(set *ProjectSet) bool {
	if set == nil {
		return true
	}
	for _, project := range set.Projects {
		if project.ErrorCode != "" {
			return true
		}
	}
	return false
}

func projectTeamLink(team string) string {
	view, err := boardViews.lookup("team")
	if err != nil || view.nav == cliOnly {
		return ""
	}
	return "#" + view.ID + "/" + url.PathEscape(team)
}

// projectPiecePR selects the newest URL-bearing reference. The source can
// record a newer PR before its permalink arrives.
func projectPiecePR(piece ProjectPiece) *ProjectPR {
	for i := len(piece.PRs) - 1; i >= 0; i-- {
		if piece.PRs[i].URL != nil && *piece.PRs[i].URL != "" {
			return &piece.PRs[i]
		}
	}
	return nil
}

func projectPieceLink(piece ProjectPiece) string {
	if ref := projectPiecePR(piece); ref != nil {
		return *ref.URL
	}
	return ""
}

func projectPieceLinkTitle(piece ProjectPiece) string {
	if ref := projectPiecePR(piece); ref != nil {
		return "Open " + ref.Ref
	}
	return ""
}

func writeProjectText(b *strings.Builder, m Model) {
	set := m.Projects
	if set == nil {
		set = emptyProjectSet("unavailable", "not_loaded")
	}
	switch set.State {
	case "empty":
		b.WriteString("No projects. The optional companion directory is absent.\n")
		return
	case "ready":
		if len(set.Projects) == 0 {
			b.WriteString("No projects are configured.\n")
		}
	default:
		fmt.Fprintf(b, "Projects unavailable: %s (%s). See Sources for readiness.\n", set.State, strings.Join(set.ErrorCodes, ", "))
		return
	}
	for _, project := range set.Projects {
		fmt.Fprintf(b, "%s\n", projectTitle(project.ProjectRecord))
		if project.ErrorCode != "" {
			fmt.Fprintf(b, "  %s\n", project.Why)
			continue
		}
		fmt.Fprintf(b, "  %s\n", projectPieceSummary(project.ProjectRecord))
		if project.Why != "" {
			fmt.Fprintf(b, "  %s\n", project.Why)
		}
		if project.Lead != nil && *project.Lead != "" {
			fmt.Fprintf(b, "  Lead lane: %s\n", *project.Lead)
		}
		if !project.Recorded {
			b.WriteString("  No project record yet. The lead adds them.\n")
		} else if len(project.Pieces) == 0 {
			b.WriteString("  No pieces recorded. The lead adds them.\n")
		}
		for _, area := range project.Areas {
			title := area.Title
			if title == "" {
				title = area.Key
			}
			fmt.Fprintf(b, "  %s (%s)\n", title, projectAreaMeta(area))
			for _, piece := range project.Pieces {
				if piece.Area == area.Key {
					fmt.Fprintf(b, "    #%d %s · %s\n", piece.N, piece.Title, projectPieceNote(piece))
				}
			}
			repo := ""
			if area.Repo != nil {
				repo = *area.Repo
			}
			teams := projectTeamsIn(set, repo)
			if len(teams) > 0 {
				names := make([]string, 0, len(teams))
				for _, team := range teams {
					names = append(names, team.Team)
				}
				fmt.Fprintf(b, "    %s: %s\n", map[bool]string{true: "Team", false: "Teams"}[len(teams) == 1], strings.Join(names, ", "))
			} else if set.TeamsRecorded {
				b.WriteString("    No team works in this repo.\n")
			} else {
				b.WriteString("    Teams: not recorded\n")
			}
		}
		b.WriteString("  Your tasks: ")
		if len(project.Tasks) == 0 {
			b.WriteString("none")
		}
		for i, task := range project.Tasks {
			if i > 0 {
				b.WriteString("; ")
			}
			fmt.Fprintf(b, "%s %s", task.ID, task.Label)
			if task.Status == "started" {
				b.WriteString(" (started)")
			}
		}
		b.WriteString("\n")
	}
	if others, available := projectOtherTeams(set); available && len(others) > 0 {
		b.WriteString("Teams outside every project area: ")
		for i, team := range others {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(team.Team)
		}
		b.WriteString("\n")
	} else if projectOtherTeamsUnknown(set) {
		b.WriteString("Teams outside every project area: unknown while a project cannot be read.\n")
	} else if !available {
		b.WriteString("Teams outside every project area: not recorded\n")
	}
}
