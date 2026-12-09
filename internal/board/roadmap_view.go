package board

import (
	"fmt"
	"strings"
)

type roadmapColumn struct {
	State string
	Label string
}

func roadmapStateLabel(state string) string {
	if label := projectStateLabels()[state]; label != "" {
		return projectStateLabel(label)
	}
	return projectStateLabel(strings.ReplaceAll(state, "_", " "))
}

// The fixed columns stay in source order. Failed and any other in-use
// states then append in first-seen order across all remaining source pieces.
func roadmapColumns(set *ProjectSet) []roadmapColumn {
	states := []string{"done", "with_reviewers", "being_built", "waiting_on_you", "not_started"}
	seen := make(map[string]bool, len(states)+1)
	for _, state := range states {
		seen[state] = true
	}
	if set != nil {
		for _, project := range set.Projects {
			if project.ErrorCode != "" {
				continue
			}
			for _, piece := range project.Pieces {
				if piece.State != "" && !seen[piece.State] {
					seen[piece.State] = true
					states = append(states, piece.State)
				}
			}
		}
	}
	columns := make([]roadmapColumn, 0, len(states))
	for _, state := range states {
		columns = append(columns, roadmapColumn{State: state, Label: roadmapStateLabel(state)})
	}
	return columns
}

func roadmapColspan(columns []roadmapColumn) int { return len(columns) + 1 }

func roadmapPieceNote(piece ProjectPiece) string {
	if piece.State == "not_started" && len(piece.Waits) > 0 {
		return projectPieceNote(piece)
	}
	if ref := projectPiecePR(piece); ref != nil {
		return ref.Ref
	}
	if len(piece.PRs) > 0 {
		return piece.PRs[len(piece.PRs)-1].Ref
	}
	return ""
}

func roadmapHasPieces(set *ProjectSet) bool {
	if set == nil {
		return false
	}
	for _, project := range set.Projects {
		if project.ErrorCode == "" && len(project.Pieces) > 0 {
			return true
		}
	}
	return false
}

func roadmapHasUnreachableRecord(set *ProjectSet) bool {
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

func writeRoadmapText(b *strings.Builder, m Model) {
	set := m.Projects
	if set == nil {
		set = emptyProjectSet("unavailable", "not_loaded")
	}
	switch set.State {
	case "empty":
		b.WriteString("No projects are configured.\n")
		return
	case "ready":
		if len(set.Projects) == 0 {
			b.WriteString("No projects are configured.\n")
			return
		}
	default:
		b.WriteString(projectSetWhy(set) + "\n")
		return
	}
	if !roadmapHasPieces(set) && !roadmapHasUnreachableRecord(set) {
		b.WriteString("Nothing on the roadmap yet: no pieces are recorded.\n")
	}
	columns := roadmapColumns(set)
	for _, project := range set.Projects {
		fmt.Fprintf(b, "%s\n", projectTitle(project.ProjectRecord))
		if project.ErrorCode != "" {
			fmt.Fprintf(b, "  %s\n", project.Why)
			continue
		}
		if project.Why != "" {
			fmt.Fprintf(b, "  %s\n", project.Why)
		}
		for _, area := range project.Areas {
			title := area.Title
			if title == "" {
				title = area.Key
			}
			fmt.Fprintf(b, "  %s (%s)\n", title, projectAreaMeta(area))
			for _, column := range columns {
				for _, piece := range project.Pieces {
					if piece.Area != area.Key || piece.State != column.State {
						continue
					}
					fmt.Fprintf(b, "    [%s] #%d %s", column.Label, piece.N, piece.Title)
					if note := roadmapPieceNote(piece); note != "" {
						fmt.Fprintf(b, " · %s", note)
					}
					b.WriteString("\n")
				}
			}
		}
	}
	b.WriteString("Columns are piece states. AMQ records no live, staging or release batch, so those are not shown.\n")
}
