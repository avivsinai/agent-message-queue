package launch

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func ghosttyConsultantPlan(consultants, coders int) Plan {
	plan := ghosttyTestPlan("", "019c5a10-75d8-7eef-8db7-5ee77f704000")
	plan.Agents = plan.Agents[:1]
	plan.Agents[0].Handle = "collab-lead"
	plan.Agents[0].Cwd = ""
	handles := make([]string, 0, consultants+coders)
	for i := 1; i <= consultants; i++ {
		handles = append(handles, fmt.Sprintf("collab-consultant-%d", i))
	}
	for i := 1; i <= coders; i++ {
		handles = append(handles, fmt.Sprintf("collab-%d", i))
	}
	for i, handle := range handles {
		plan.Agents = append(plan.Agents, AgentPlan{
			Handle: handle, Argv: []string{"/bin/sleep", "60"},
			AdapterMode: AdapterModeMint, ResumePolicy: ResumeFresh, LaunchNonce: plan.Agents[0].LaunchNonce,
			ConversationID: fmt.Sprintf("019c5a10-75d8-7eef-8db7-5ee77f704%03x", i+1),
		})
	}
	return plan
}

func TestGhosttyConsultantsUseRowFirstSplitTree(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	plan := ghosttyConsultantPlan(2, 2)
	project := t.TempDir()
	for i := range plan.Agents {
		plan.Agents[i].Cwd = project
	}
	plan.Agents[1].Handle = "collab-consultant-2"
	plan.Agents[2].Handle = "collab-consultant-1"
	handles := make([]string, len(plan.Agents))
	for i, agent := range plan.Agents {
		handles[i] = agent.Handle
	}
	consultantNs := []int{2, 1}
	created, err := backend.Create(CreateRequest{
		ProjectRoot: project, Session: "collab", Root: tmuxTestRoot(t, handles...), Plan: plan,
		AMQPath:   writeGhosttySleepAMQ(t),
		Placement: &Placement{Target: PlacementTargetNewWindow, Layout: PlacementLayoutMain, ConsultantNs: consultantNs},
	})
	if err != nil {
		t.Fatal(err)
	}
	terms := fake.windows[0].terminals
	var got []string
	equalizes := 0
	for _, call := range fake.ops() {
		if call[0] == "split" {
			got = append(got, call[1]+" "+call[3])
		}
		if call[0] == "main-layout" {
			equalizes++
		}
	}
	if equalizes != 1 {
		t.Fatalf("equalize calls = %d, want 1", equalizes)
	}
	want := []string{terms[0] + " down", terms[0] + " right", terms[2] + " right", terms[1] + " right"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("split tree = %#v, want %#v", got, want)
	}
	creationToDeclaration := []int{0, 2, 3, 1, 4}
	for declaration, creation := range creationToDeclaration {
		resource := created.Binding.Resources.Resources[declaration+2]
		if resource.Agent != plan.Agents[declaration].Handle || !strings.HasSuffix(resource.OpaqueID, terms[creation]) {
			t.Errorf("declaration %d bound to wrong returned terminal: %#v", declaration, resource)
		}
	}
}

type fakeGhosttyGeometry struct {
	ids            []string
	widths         map[string]float64
	cellPoints     float64
	calls          [][]string
	afterLead      int
	equalizedTotal int
}

func newFakeGhosttyGeometry(ids []string, totalPoints, cellPoints float64) *fakeGhosttyGeometry {
	totalColumns := totalPoints / cellPoints
	widths := map[string]float64{ids[0]: totalColumns * 0.5}
	remaining := totalColumns - widths[ids[0]]
	for i := 1; i < len(ids); i++ {
		if i < len(ids)-1 {
			widths[ids[i]] = remaining / 2
			remaining -= widths[ids[i]]
		} else {
			widths[ids[i]] = remaining
		}
	}
	return &fakeGhosttyGeometry{ids: ids, widths: widths, cellPoints: cellPoints}
}

func (f *fakeGhosttyGeometry) columns(tty string) (int, error) {
	id := strings.TrimSuffix(tty, ".tty")
	width, ok := f.widths[id]
	if !ok || width <= 0 {
		return 0, errors.New("tty columns unavailable")
	}
	return max(1, int(width)), nil
}

func (f *fakeGhosttyGeometry) run(_ context.Context, args ...string) (string, error) {
	f.calls = append(f.calls, append([]string(nil), args...))
	switch args[0] {
	case "terminal-tty":
		return args[1] + ".tty", nil
	case "main-layout":
		total := 0.0
		for _, width := range f.widths {
			total += width
		}
		equal := total / float64(len(f.ids))
		f.equalizedTotal = 0
		for _, id := range f.ids {
			f.widths[id] = equal
			f.equalizedTotal += max(1, int(equal))
		}
		return "ok", nil
	case "resize-split":
		amount, err := strconv.Atoi(args[3])
		if err != nil {
			return "", err
		}
		index := -1
		for i, id := range f.ids {
			if id == args[1] {
				index = i
				break
			}
		}
		if index < 0 || index == len(f.ids)-1 {
			return "", errors.New("unknown resize target")
		}
		delta := float64(amount) / f.cellPoints
		if args[2] == "left" {
			delta = -delta
		}
		before := f.widths[args[1]]
		subtreeTotal, rightTotal := before, 0.0
		for i := index + 1; i < len(f.ids); i++ {
			subtreeTotal += f.widths[f.ids[i]]
			rightTotal += f.widths[f.ids[i]]
		}
		after := math.Min(subtreeTotal*0.9, math.Max(subtreeTotal*0.1, before+delta))
		scale := (subtreeTotal - after) / rightTotal
		f.widths[args[1]] = after
		for i := index + 1; i < len(f.ids); i++ {
			f.widths[f.ids[i]] *= scale
		}
		return "ok", nil
	default:
		return "", fmt.Errorf("unknown geometry op %q", args[0])
	}
}

func TestGhosttyConsultantRatiosUseMeasuredDividerMovement(t *testing.T) {
	for _, consultants := range []int{1, 2, 3, 5} {
		for _, totalPoints := range []float64{400, 1200, 3700} {
			cellPoints := 8.0
			t.Run(fmt.Sprintf("n%d/size%.0f/cell%.1f", consultants, totalPoints, cellPoints), func(t *testing.T) {
				ids := []string{"lead"}
				consultantNs := make([]int, 0, consultants)
				for i := 1; i <= consultants; i++ {
					ids = append(ids, fmt.Sprintf("consultant-%d", i))
					consultantNs = append(consultantNs, i)
				}
				fake := newFakeGhosttyGeometry(ids, totalPoints, cellPoints)
				backend := NewGhosttyBackend()
				backend.run = fake.run
				backend.ttyColumns = fake.columns
				backend.sleep = func(context.Context, time.Duration) error { return nil }
				var logLines strings.Builder
				backend.logf = func(format string, args ...any) { fmt.Fprintf(&logLines, format+"\n", args...) }
				totalColumns := 0.0
				for _, id := range ids {
					cols, err := fake.columns(id + ".tty")
					if err != nil {
						t.Fatal(err)
					}
					totalColumns += float64(cols)
				}
				if err := backend.layoutCreatedTerminals("window-1", Placement{Layout: PlacementLayoutMain, ConsultantNs: consultantNs}, ids); err != nil {
					t.Fatal(err)
				}
				if fake.equalizedTotal > 0 {
					totalColumns = float64(fake.equalizedTotal)
				}
				if err := validateConsultantWidth(int(totalColumns), consultants); err != nil {
					for _, call := range fake.calls {
						if call[0] == "resize-split" {
							t.Fatalf("physical refusal resized the row: %v", fake.calls)
						}
					}
					if !strings.Contains(logLines.String(), "at least 10 columns") {
						t.Fatalf("physical refusal was not logged: %q", logLines.String())
					}
					return
				}
				if fake.afterLead == 0 {
					for i := 1; i < len(ids); i++ {
						fake.afterLead += int(fake.widths[ids[i]])
					}
				}
				final := make([]int, len(ids))
				for i, id := range ids {
					cols, err := fake.columns(id + ".tty")
					if err != nil {
						t.Fatal(err)
					}
					final[i] = cols
				}
				if delta := math.Abs(float64(final[0]) - math.Round(0.7*totalColumns)); delta > 1 {
					t.Errorf("lead columns = %d, target %.3f, delta %.3f; widths=%v calls=%v", final[0], 0.7*totalColumns, delta, fake.widths, fake.calls)
				}
				minConsultant, maxConsultant := final[1], final[1]
				for i := 1; i < len(final); i++ {
					minConsultant = min(minConsultant, final[i])
					maxConsultant = max(maxConsultant, final[i])
					average := float64(fake.afterLead) / float64(consultants)
					if delta := math.Abs(float64(final[i]) - average); delta > 1 {
						t.Errorf("consultant %d columns = %d, remainder average %.3f, delta %.3f; widths=%v calls=%v", i, final[i], average, delta, fake.widths, fake.calls)
					}
				}
				if maxConsultant-minConsultant > 1 {
					t.Errorf("consultant widths differ by %d: %v; widths=%v calls=%v", maxConsultant-minConsultant, final, fake.widths, fake.calls)
				}
				if len(fake.calls) == 0 || fake.calls[0][0] != "main-layout" {
					t.Fatalf("fresh tree was not equalized before measurement: %v", fake.calls)
				}
				moves := make(map[string]int)
				equalizes, ttyReads := 0, 0
				for _, call := range fake.calls {
					if call[0] == "main-layout" {
						equalizes++
					}
					if call[0] == "resize-split" {
						moves[call[1]]++
					}
					if call[0] == "terminal-tty" {
						ttyReads++
					}
				}
				if equalizes != 1 {
					t.Errorf("equalize calls = %d, want 1", equalizes)
				}
				if ttyReads != len(ids) {
					t.Errorf("terminal-tty calls = %d, want one initial read per pane (%d)", ttyReads, len(ids))
				}
				for id, count := range moves {
					if count > 3 {
						t.Errorf("%s used %d resize moves, want at most 3", id, count)
					}
				}
				wantLog := fmt.Sprintf("ghostty consultant layout applied: window window-1; resize moves %d; measured columns %v; window columns %d", moves[ids[0]], final, int(totalColumns))
				if got := strings.TrimSpace(logLines.String()); got != wantLog {
					t.Errorf("success log = %q, want %q", got, wantLog)
				}
			})
		}
	}
}

// F4: a refused resize must not be reported as an accepted move.
func TestGhosttyResizeScriptChecksRefusal(t *testing.T) {
	script, err := ghosttyScript("resize-split")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, "set accepted to perform action") || !strings.Contains(script, "if accepted is not true then error") {
		t.Fatalf("resize refusal is not checked:\n%s", script)
	}
}

func TestGhosttyLayoutFailureRecovery(t *testing.T) {
	tests := []struct {
		name          string
		ids           []string
		consultantNs  []int
		arrange       func(*GhosttyBackend, *fakeGhosttyGeometry)
		wantLead      int
		wantEqualizes int
		wantMoves     int
		wantMeasured  string
		wantLogs      []string
	}{
		{
			name: "F7 tty read fails", consultantNs: []int{1},
			arrange: func(backend *GhosttyBackend, _ *fakeGhosttyGeometry) {
				backend.ttyColumns = func(string) (int, error) { return 0, errors.New("read denied") }
			},
			wantEqualizes: 1, wantMoves: 0, wantMeasured: "[? ?]",
			wantLogs: []string{"read denied", "retaining the split tree", "window window-1"},
		},
		{
			name: "F7 probe does not settle", consultantNs: []int{1},
			arrange: func(backend *GhosttyBackend, fake *fakeGhosttyGeometry) {
				run := fake.run
				backend.run = func(ctx context.Context, args ...string) (string, error) {
					if args[0] == "resize-split" {
						fake.calls = append(fake.calls, append([]string(nil), args...))
						return "ok", nil
					}
					return run(ctx, args...)
				}
			},
			wantEqualizes: 1, wantMoves: 1, wantMeasured: "[75 75]",
			wantLogs: []string{"resize did not change terminal columns", "window window-1"},
		},
		{
			name: "F2 correction failure restores even split", consultantNs: []int{1},
			arrange: func(backend *GhosttyBackend, fake *fakeGhosttyGeometry) {
				resizes := 0
				run := fake.run
				backend.run = func(ctx context.Context, args ...string) (string, error) {
					if args[0] == "resize-split" {
						resizes++
						if resizes == 2 {
							return "", errors.New("injected correction failure")
						}
					}
					return run(ctx, args...)
				}
			},
			wantLead: 75, wantEqualizes: 2, wantMoves: -1,
			wantLogs: []string{"injected correction failure", "window window-1"},
		},
		{
			name: "F3 initial equalize refusal", consultantNs: []int{1},
			arrange: func(backend *GhosttyBackend, fake *fakeGhosttyGeometry) {
				run := fake.run
				backend.run = func(ctx context.Context, args ...string) (string, error) {
					if args[0] == "main-layout" {
						return "", errors.New(ghosttyEqualizeRefused)
					}
					return run(ctx, args...)
				}
			},
			wantEqualizes: -1, wantMoves: 0,
			wantLogs: []string{ghosttyEqualizeRefused, "window window-1"},
		},
		{
			name: "F2 recovery equalize failure logs both causes", consultantNs: []int{1},
			arrange: func(backend *GhosttyBackend, fake *fakeGhosttyGeometry) {
				resizes := 0
				run := fake.run
				backend.run = func(ctx context.Context, args ...string) (string, error) {
					if args[0] == "main-layout" && resizes > 0 {
						return "", errors.New(ghosttyEqualizeRefused)
					}
					if args[0] == "resize-split" {
						resizes++
						if resizes == 2 {
							return "", errors.New("injected correction failure")
						}
					}
					return run(ctx, args...)
				}
			},
			wantEqualizes: -1, wantMoves: -1,
			wantLogs: []string{"injected correction failure", ghosttyEqualizeRefused, "window window-1"},
		},
		{
			name: "F2 read error after accepted resize restores even split", consultantNs: []int{1},
			arrange: func(backend *GhosttyBackend, fake *fakeGhosttyGeometry) {
				resizes := 0
				run := fake.run
				backend.run = func(ctx context.Context, args ...string) (string, error) {
					if args[0] == "resize-split" {
						resizes++
					}
					return run(ctx, args...)
				}
				backend.ttyColumns = func(tty string) (int, error) {
					if resizes > 0 {
						return 0, errors.New("read after accepted resize")
					}
					return fake.columns(tty)
				}
			},
			wantLead: 75, wantEqualizes: 2, wantMoves: -1,
			wantLogs: []string{"read after accepted resize", "window window-1"},
		},
		{
			name: "F3 main-layout equalize refusal", ids: []string{"lead", "coder-1"},
			arrange: func(backend *GhosttyBackend, fake *fakeGhosttyGeometry) {
				run := fake.run
				backend.run = func(ctx context.Context, args ...string) (string, error) {
					if args[0] == "main-layout" {
						return "", errors.New(ghosttyEqualizeRefused)
					}
					return run(ctx, args...)
				}
			},
			wantEqualizes: -1, wantMoves: 0,
			wantLogs: []string{ghosttyEqualizeRefused, "retaining the split tree"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ids := test.ids
			if ids == nil {
				ids = []string{"lead", "consultant-1"}
			}
			fake := newFakeGhosttyGeometry(ids, 1200, 8)
			backend := NewGhosttyBackend()
			backend.run, backend.ttyColumns = fake.run, fake.columns
			backend.sleep = func(context.Context, time.Duration) error { return nil }
			test.arrange(backend, fake)
			var logLines strings.Builder
			backend.logf = func(format string, args ...any) { fmt.Fprintf(&logLines, format+"\n", args...) }
			if err := backend.layoutCreatedTerminals("window-1", Placement{Layout: PlacementLayoutMain, ConsultantNs: test.consultantNs}, ids); err != nil {
				t.Fatalf("layout failure failed launch: %v", err)
			}
			moves, equalizes := 0, 0
			for _, call := range fake.calls {
				if call[0] == "main-layout" {
					equalizes++
				}
				if call[0] == "resize-split" {
					moves++
				}
			}
			if test.wantMoves >= 0 && moves != test.wantMoves {
				t.Fatalf("resize moves = %d, want %d; calls=%v", moves, test.wantMoves, fake.calls)
			}
			if test.wantEqualizes >= 0 && equalizes != test.wantEqualizes {
				t.Fatalf("equalizes = %d, want %d; calls=%v", equalizes, test.wantEqualizes, fake.calls)
			}
			if test.wantLead > 0 {
				lead, err := fake.columns("lead.tty")
				if err != nil || lead != test.wantLead {
					t.Fatalf("lead columns = %d, %v; want %d", lead, err, test.wantLead)
				}
			}
			if test.wantMeasured != "" && !strings.Contains(logLines.String(), "measured columns "+test.wantMeasured) {
				t.Fatalf("measured columns missing from log: %q", logLines.String())
			}
			for _, want := range test.wantLogs {
				if !strings.Contains(logLines.String(), want) {
					t.Errorf("log %q does not contain %q", logLines.String(), want)
				}
			}
		})
	}
}

// F1: the settle budget uses injected polls, not the wall clock.
func TestGhosttySettleUsesInjectedPollBudget(t *testing.T) {
	backend := NewGhosttyBackend()
	backend.ttyColumns = func(string) (int, error) { return 0, errors.New("read denied") }
	sleeps := 0
	backend.sleep = func(context.Context, time.Duration) error { sleeps++; return nil }
	if _, err := backend.settledGhosttyColumns(context.Background(), "tty", 0); err == nil {
		t.Fatal("persistent tty failure settled")
	}
	if sleeps != ghosttySettlePollCount {
		t.Fatalf("injected sleeps = %d, want %d", sleeps, ghosttySettlePollCount)
	}
}

func TestGhosttyValidSmallWindowUsesLargerProbe(t *testing.T) {
	ids := []string{"lead", "consultant-1"}
	fake := newFakeGhosttyGeometry(ids, 1200, 30) // 40 columns; 30% = 12, so valid.
	backend := NewGhosttyBackend()
	backend.run, backend.ttyColumns = fake.run, fake.columns
	backend.sleep = func(context.Context, time.Duration) error { return nil }
	backend.logf = func(string, ...any) {}
	if err := backend.layoutCreatedTerminals("window-1", Placement{Layout: PlacementLayoutMain, ConsultantNs: []int{1}}, ids); err != nil {
		t.Fatal(err)
	}
	lead, err := fake.columns("lead.tty")
	if err != nil {
		t.Fatal(err)
	}
	if lead != 28 {
		t.Fatalf("valid 40-column layout lead = %d, want 70%% = 28; widths=%v calls=%v", lead, fake.widths, fake.calls)
	}
	var probes []string
	for _, call := range fake.calls {
		if call[0] == "resize-split" {
			probes = append(probes, call[3])
		}
	}
	if len(probes) != 3 || probes[0] != "24" || probes[1] != "100" {
		t.Fatalf("zero-column probe did not use the larger probe: %v", probes)
	}
}

// Regression: the final resize must wait for delayed PTY visibility instead
// of accepting two stale readings and reverting a valid layout.
func TestGhosttyFinalResizeWaitsForVisibleColumns(t *testing.T) {
	ids := []string{"lead", "consultant-1"}
	fake := newFakeGhosttyGeometry(ids, 1200, 30)
	backend := NewGhosttyBackend()
	columns := fake.columns
	staleColumns, staleReads := 0, 0
	run := fake.run
	backend.run = func(ctx context.Context, args ...string) (string, error) {
		if args[0] == "resize-split" {
			var err error
			staleColumns, err = columns("lead.tty")
			if err != nil {
				return "", err
			}
			out, err := run(ctx, args...)
			staleReads = 2
			return out, err
		}
		return run(ctx, args...)
	}
	backend.ttyColumns = func(tty string) (int, error) {
		if tty == "lead.tty" && staleReads > 0 {
			staleReads--
			return staleColumns, nil
		}
		return columns(tty)
	}
	backend.sleep = func(context.Context, time.Duration) error { return nil }
	backend.logf = func(string, ...any) {}
	if err := backend.layoutCreatedTerminals("window-1", Placement{Layout: PlacementLayoutMain, ConsultantNs: []int{1}}, ids); err != nil {
		t.Fatal(err)
	}
	lead, err := columns("lead.tty")
	if err != nil || lead != 28 {
		t.Fatalf("delayed final resize lead = %d, %v; want 28", lead, err)
	}
	moves, equalizes := 0, 0
	for _, call := range fake.calls {
		if call[0] == "resize-split" {
			moves++
		}
		if call[0] == "main-layout" {
			equalizes++
		}
	}
	if moves != 3 || equalizes != 1 {
		t.Fatalf("delayed final resize reverted the layout: moves=%d equalizes=%d calls=%v", moves, equalizes, fake.calls)
	}
}

// F3: a refused equalize must not be reported as an accepted layout.
func TestGhosttyEqualizeScriptChecksRefusal(t *testing.T) {
	script, err := ghosttyScript("main-layout")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, "set accepted to perform action") || !strings.Contains(script, `if accepted is not true then error "ghostty equalize refused"`) {
		t.Fatalf("equalize refusal is not checked:\n%s", script)
	}
}

func TestGhosttyCorrectionStallDoesNotRetryLargeProbe(t *testing.T) {
	ids := []string{"lead", "consultant-1"}
	fake := newFakeGhosttyGeometry(ids, 99*5.4, 5.4)
	backend := NewGhosttyBackend()
	backend.run, backend.ttyColumns = fake.run, fake.columns
	backend.sleep = func(context.Context, time.Duration) error { return nil }
	backend.logf = func(string, ...any) {}
	if err := backend.layoutCreatedTerminals("window-1", Placement{Layout: PlacementLayoutMain, ConsultantNs: []int{1}}, ids); err != nil {
		t.Fatal(err)
	}
	lead, err := fake.columns("lead.tty")
	if err != nil {
		t.Fatal(err)
	}
	moves, equalizes := 0, 0
	for _, call := range fake.calls {
		if call[0] == "resize-split" {
			moves++
		}
		if call[0] == "main-layout" {
			equalizes++
		}
	}
	if math.Abs(float64(lead)-69) > 1 || moves != 2 || equalizes != 1 {
		t.Fatalf("correction stall: lead=%d moves=%d equalizes=%d calls=%v", lead, moves, equalizes, fake.calls)
	}
}
