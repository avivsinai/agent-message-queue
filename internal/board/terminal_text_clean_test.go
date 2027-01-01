package board

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
)

func TestTerminalTextCleansRemainingRawNames(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name   string
		input  string
		render func(string) string
		want   string
	}{
		{
			name: "team request inbox trust folder and argv",
			// Review finding: the launch folder and seat command could forge owner approval text.
			render: func(hostile string) string {
				request := TeamRequest{TeamRequestTrust: TeamRequestTrust{
					TrustRequired: true, TrustProjectRoot: hostile,
					TrustSeats: []TeamRequestSeat{{Handle: "builder", Argv: []string{"worker", hostile}, BypassArgs: []string{hostile}}},
				}}
				var out strings.Builder
				writeInbox(&out, Inbox{Items: []OwnerItem{{
					ID: "team-request", Title: "Create team", teamRequest: &OwnerActionRecord{TeamRequest: &request},
				}}}, now, true)
				return out.String()
			},
		},
		{
			name:  "invalid UTF-8 is a control",
			input: "\x9b",
			// Review finding: a raw 0x9b byte passed exact validation as a replacement rune.
			render: func(hostile string) string { return strconv.FormatBool(hasControl(hostile)) },
			want:   "true",
		},
		{
			name: "team question subject",
			// Review finding: an owner question subject printed raw in the Team timeline.
			render: func(hostile string) string {
				var out strings.Builder
				writeTeam(&out, TeamViewPage{Sessions: []TeamSessionPage{{
					Name: "team", Conversation: TeamConversation{events: []TeamTimelineEntry{{
						Question: &TeamOwnerQuestion{Title: hostile, StateLabel: "Waits for you"},
					}}},
				}}})
				return out.String()
			},
		},
		{
			name: "model quality launch model",
			// Review finding: the launch model printed raw in model-quality text.
			render: func(hostile string) string {
				var out strings.Builder
				writeModelsText(&out, Model{Models: &ModelsReport{Models: []ModelQuality{{Model: hostile}}}})
				return out.String()
			},
		},
		{
			name:  "model quality team task and repo fields",
			input: "re\u202e\u2028po",
			// Review finding: team names, task ids and repo folder names printed raw in model-quality text.
			render: func(hostile string) string {
				repo := "/work/" + hostile
				var out strings.Builder
				writeModelsText(&out, Model{Models: &ModelsReport{Models: []ModelQuality{{
					Model: "model", Team: hostile,
					Tagged: []ModelMiss{{Miss: "X1", Examples: []ModelExample{{
						Task: hostile, Team: hostile, Repo: &repo,
					}}}},
				}}}})
				return out.String()
			},
		},
		{
			name: "retro review launch model",
			// Review finding: the latest review's launch model printed raw in retro text.
			render: func(hostile string) string {
				var out strings.Builder
				if err := WriteRetroReviewText(&out, RetroReviewReport{Seats: []RetroReviewSeat{{
					Handle: "reviewer", LeadModel: hostile, LeadModelStatus: ModelObserved,
				}}}); err != nil {
					t.Fatal(err)
				}
				return out.String()
			},
		},
		{
			name: "quality change todo fields",
			// Review finding: the model, miss, template and edit printed raw in the quality todo.
			render: func(hostile string) string {
				var out strings.Builder
				writeModelsText(&out, Model{Models: &ModelsReport{QualityChange: &QualityChangeEvaluation{
					Change: QualityChange{Model: hostile, Miss: hostile, Template: hostile, Edit: hostile},
				}}})
				return out.String()
			},
		},
		{
			name: "Codex limit id headline",
			// Review finding: a metered limit id printed raw in the quota headline.
			render: func(hostile string) string {
				return quotaHeadline([]AccountUsage{{
					Label: "Codex", Active: true, Kind: usage.KindSubscription,
					Limits: []usage.Limit{{Kind: "cap", Bucket: hostile, AsOf: now}},
				}}, now)
			},
		},
		{
			name: "machine history model",
			// Review finding: a native model id printed raw in whole-machine history.
			render: func(hostile string) string {
				var out strings.Builder
				writeMachineModelRows(&out, []MachineHistoryModel{{Model: hostile, Harness: "codex"}})
				return out.String()
			},
		},
		{
			name: "status release tag",
			// Review finding: an unreleased summary printed its repository release tag raw.
			render: func(hostile string) string {
				var out strings.Builder
				writeStatus(&out, Model{GeneratedAt: now, Unreleased: []UnreleasedSummary{{Repo: "repo", Release: hostile}}})
				return out.String()
			},
		},
		{
			name: "imported instruction dates",
			// Review finding: imported promise re-date timestamps printed raw in instruction text.
			render: func(hostile string) string {
				var out strings.Builder
				writeInstructions(&out, Model{InstructionsRead: true, Instructions: []OwnerInstruction{{
					Promises: []instruction.Promise{{Number: 1, History: []instruction.PromiseRedate{{
						PreviousDue: hostile, RedatedAt: hostile,
					}}}},
				}}})
				return out.String()
			},
		},
		{
			name: "new team coordinator",
			// Review finding: the coordinator handle and session printed raw in New team text.
			render: func(hostile string) string {
				var out strings.Builder
				writeNewTeam(&out, Model{
					Config: Config{TeamRoots: []TeamRepository{{Name: "repo", Harness: "codex"}}},
					Roster: []RosterSession{{Agents: []RosterAgent{{RosterEntry: RosterEntry{
						Session: hostile, Handle: hostile, Role: "coordinator",
					}}}}},
				})
				return out.String()
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			input := test.input
			if input == "" {
				input = "re\x1b[2J\npo\x9b"
			}
			got := test.render(input)
			if test.want != "" && got != test.want {
				t.Fatalf("render = %q, want %q", got, test.want)
			}
			if strings.Contains(got, "\x1b") || strings.Contains(got, "\x9b") || strings.Contains(got, "\npo") ||
				strings.Contains(got, "\u202e") || strings.Contains(got, "\u2028") {
				t.Fatalf("terminal text contains a raw control or forged line: %q", got)
			}
		})
	}
}
