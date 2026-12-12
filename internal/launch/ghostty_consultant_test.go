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
		Placement: &Placement{Target: PlacementTargetNewWindow, Layout: PlacementLayoutMain, Consultant: true, ConsultantNs: consultantNs},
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
	for _, consultants := range []int{1, 2, 3, 4, 5, 6, 8, 9, 12} {
		for _, totalPoints := range []float64{400, 600, 1000, 2300, 3000, 3700, 5000} {
			for _, cellPoints := range []float64{5, 6, 7, 8, 8.4, 9, 10, 11, 12, 13, 14} {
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
					if err := backend.layoutCreatedTerminals(Placement{Layout: PlacementLayoutMain, Consultant: true, ConsultantNs: consultantNs}, ids); err != nil {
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
					equalizes := 0
					for _, call := range fake.calls {
						if call[0] == "main-layout" {
							equalizes++
						}
						if call[0] == "resize-split" {
							moves[call[1]]++
						}
					}
					if equalizes != 1 {
						t.Errorf("equalize calls = %d, want 1", equalizes)
					}
					for id, count := range moves {
						if count > 3 {
							t.Errorf("%s used %d resize moves, want at most 3", id, count)
						}
					}
					wantLog := fmt.Sprintf("ghostty consultant layout applied: resize moves %d; measured columns %v; window columns %d", moves[ids[0]], final, int(totalColumns))
					if got := strings.TrimSpace(logLines.String()); got != wantLog {
						t.Errorf("success log = %q, want %q", got, wantLog)
					}
				})
			}
		}
	}
}

func TestGhosttyResizeScriptChecksRefusal(t *testing.T) {
	script, err := ghosttyScript("resize-split")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, "set accepted to perform action") || !strings.Contains(script, "if accepted is not true then error") {
		t.Fatalf("resize refusal is not checked:\n%s", script)
	}
}

func TestGhosttyFakeDividerClampKeepsColumnsPositive(t *testing.T) {
	fake := newFakeGhosttyGeometry([]string{"lead", "consultant-1", "consultant-2"}, 1000, 8)
	if _, err := fake.run(context.Background(), "resize-split", "lead", "right", "100000"); err != nil {
		t.Fatal(err)
	}
	for _, id := range fake.ids {
		cols, err := fake.columns(id + ".tty")
		if err != nil || cols < 1 {
			t.Fatalf("clamped pane %s columns = %d, %v", id, cols, err)
		}
	}
	if got := int(fake.widths["lead"]); got != 112 {
		t.Fatalf("clamped lead columns = %d, want 112", got)
	}
}

func TestGhosttyConsultantGeometryFailureKeepsTree(t *testing.T) {
	for _, test := range []struct {
		name       string
		readError  bool
		wantMoves  int
		wantLogBit string
		wantCols   string
	}{
		{name: "tty read fails", readError: true, wantLogBit: "read denied", wantCols: "[? ?]"},
		{name: "probe does not settle", wantMoves: 1, wantLogBit: "resize did not change terminal columns", wantCols: "[75 75]"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ids := []string{"lead", "consultant-1"}
			fake := newFakeGhosttyGeometry(ids, 1200, 8)
			backend := NewGhosttyBackend()
			backend.run = fake.run
			backend.ttyColumns = fake.columns
			backend.sleep = func(context.Context, time.Duration) error { return nil }
			if test.readError {
				backend.ttyColumns = func(string) (int, error) { return 0, errors.New("read denied") }
			} else {
				run := fake.run
				backend.run = func(ctx context.Context, args ...string) (string, error) {
					if args[0] == "resize-split" {
						fake.calls = append(fake.calls, append([]string(nil), args...))
						return "ok", nil
					}
					return run(ctx, args...)
				}
			}
			var logLines strings.Builder
			backend.logf = func(format string, args ...any) { fmt.Fprintf(&logLines, format+"\n", args...) }
			err := backend.layoutCreatedTerminals(Placement{Layout: PlacementLayoutMain, Consultant: true, ConsultantNs: []int{1}}, ids)
			if err != nil {
				t.Fatalf("geometry failure failed launch layout: %v", err)
			}
			moves := 0
			equalizes := 0
			for _, call := range fake.calls {
				if call[0] == "main-layout" {
					equalizes++
				}
				if call[0] == "resize-split" {
					moves++
				}
			}
			if moves != test.wantMoves || equalizes != 1 {
				t.Fatalf("resize moves = %d, equalizes = %d; want %d, 1; calls %v", moves, equalizes, test.wantMoves, fake.calls)
			}
			if !strings.Contains(logLines.String(), "measured columns "+test.wantCols) {
				t.Fatalf("final measured columns missing from log: %q", logLines.String())
			}
			if !strings.Contains(logLines.String(), "retaining the split tree") || !strings.Contains(logLines.String(), test.wantLogBit) {
				t.Fatalf("geometry failure log = %q, want %q", logLines.String(), test.wantLogBit)
			}
		})
	}
}

func TestGhosttyValidSmallWindowUsesLargerProbe(t *testing.T) {
	ids := []string{"lead", "consultant-1"}
	fake := newFakeGhosttyGeometry(ids, 1200, 30) // 40 columns; 30% = 12, so valid.
	backend := NewGhosttyBackend()
	backend.run, backend.ttyColumns = fake.run, fake.columns
	backend.sleep = func(context.Context, time.Duration) error { return nil }
	backend.logf = func(string, ...any) {}
	if err := backend.layoutCreatedTerminals(Placement{Layout: PlacementLayoutMain, Consultant: true, ConsultantNs: []int{1}}, ids); err != nil {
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

func TestGhosttyRoundedClampGeometrySweep(t *testing.T) {
	failures, checked := 0, 0
	for consultants := 1; consultants <= 12; consultants++ {
		for cell := 5.0; cell <= 14; cell++ {
			for total := 40; total <= 500; total++ {
				ids := []string{"lead"}
				ns := make([]int, 0, consultants)
				for i := 1; i <= consultants; i++ {
					ids = append(ids, fmt.Sprintf("consultant-%d", i))
					ns = append(ns, i)
				}
				equalizedTotal := len(ids) * int(float64(total)/float64(len(ids)))
				if validateConsultantWidth(equalizedTotal, consultants) != nil {
					continue
				}
				fake := newFakeGhosttyGeometry(ids, float64(total)*cell, cell)
				backend := NewGhosttyBackend()
				backend.run, backend.ttyColumns = fake.run, fake.columns
				backend.sleep = func(context.Context, time.Duration) error { return nil }
				backend.logf = func(string, ...any) {}
				checked++
				if err := backend.layoutGhosttyConsultants(Placement{Layout: PlacementLayoutMain, Consultant: true, ConsultantNs: ns}, ids); err != nil {
					failures++
					if failures <= 30 {
						t.Logf("valid practical geometry failed: n=%d cell=%v total=%d: %v; widths=%v calls=%v", consultants, cell, total, err, fake.widths, fake.calls)
					}
				}
			}
		}
	}
	if checked != 31430 {
		t.Fatalf("geometry sweep covered %d cases, want 31430", checked)
	}
	if failures != 0 {
		t.Errorf("%d of %d valid practical geometry cases failed", failures, checked)
	}
}

func TestGhosttyPostResizeFailureRestoresEvenSplit(t *testing.T) {
	ids := []string{"lead", "consultant-1"}
	fake := newFakeGhosttyGeometry(ids, 1200, 8)
	backend := NewGhosttyBackend()
	resizes := 0
	backend.run = func(ctx context.Context, args ...string) (string, error) {
		if args[0] == "resize-split" {
			resizes++
			if resizes == 2 {
				return "", errors.New("injected correction failure")
			}
		}
		return fake.run(ctx, args...)
	}
	backend.ttyColumns = fake.columns
	backend.sleep = func(context.Context, time.Duration) error { return nil }
	var logLines strings.Builder
	backend.logf = func(format string, args ...any) { fmt.Fprintf(&logLines, format+"\n", args...) }
	if err := backend.layoutCreatedTerminals(Placement{Layout: PlacementLayoutMain, Consultant: true, ConsultantNs: []int{1}}, ids); err != nil {
		t.Fatalf("cosmetic ratio failure failed launch: %v", err)
	}
	lead, err := fake.columns("lead.tty")
	if err != nil {
		t.Fatal(err)
	}
	if lead != 75 {
		t.Fatalf("post-resize failure retained partial geometry: lead=%d want 75; widths=%v", lead, fake.widths)
	}
	equalizes := 0
	for _, call := range fake.calls {
		if call[0] == "main-layout" {
			equalizes++
		}
	}
	if equalizes != 2 || !strings.Contains(logLines.String(), "injected correction failure") {
		t.Fatalf("recovery equalizes=%d log=%q; calls=%v", equalizes, logLines.String(), fake.calls)
	}
}

func TestGhosttyEqualizeScriptChecksRefusal(t *testing.T) {
	script, err := ghosttyScript("main-layout")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, "set accepted to perform action") || !strings.Contains(script, `if accepted is not true then error "ghostty equalize refused"`) {
		t.Fatalf("equalize refusal is not checked:\n%s", script)
	}
}

func TestGhosttyEqualizeRefusalIsLogged(t *testing.T) {
	ids := []string{"lead", "consultant-1"}
	fake := newFakeGhosttyGeometry(ids, 1200, 8)
	backend := NewGhosttyBackend()
	backend.run = func(ctx context.Context, args ...string) (string, error) {
		if args[0] == "main-layout" {
			return "", errors.New("ghostty equalize refused")
		}
		return fake.run(ctx, args...)
	}
	backend.ttyColumns = fake.columns
	backend.sleep = func(context.Context, time.Duration) error { return nil }
	var logLines strings.Builder
	backend.logf = func(format string, args ...any) { fmt.Fprintf(&logLines, format+"\n", args...) }
	if err := backend.layoutCreatedTerminals(Placement{Layout: PlacementLayoutMain, Consultant: true, ConsultantNs: []int{1}}, ids); err != nil {
		t.Fatalf("initial equalize refusal failed launch: %v", err)
	}
	if !strings.Contains(logLines.String(), "ghostty equalize refused") {
		t.Fatalf("equalize refusal missing from log: %q", logLines.String())
	}
	for _, call := range fake.calls {
		if call[0] == "resize-split" {
			t.Fatalf("initial equalize refusal still resized: %v", fake.calls)
		}
	}
}

func TestGhosttyRecoveryEqualizeFailureLogsBothCauses(t *testing.T) {
	ids := []string{"lead", "consultant-1"}
	fake := newFakeGhosttyGeometry(ids, 1200, 8)
	backend := NewGhosttyBackend()
	resizes := 0
	backend.run = func(ctx context.Context, args ...string) (string, error) {
		if args[0] == "main-layout" && resizes > 0 {
			return "", errors.New("ghostty equalize refused")
		}
		if args[0] == "resize-split" {
			resizes++
			if resizes == 2 {
				return "", errors.New("injected correction failure")
			}
		}
		return fake.run(ctx, args...)
	}
	backend.ttyColumns = fake.columns
	backend.sleep = func(context.Context, time.Duration) error { return nil }
	var logLines strings.Builder
	backend.logf = func(format string, args ...any) { fmt.Fprintf(&logLines, format+"\n", args...) }
	if err := backend.layoutCreatedTerminals(Placement{Layout: PlacementLayoutMain, Consultant: true, ConsultantNs: []int{1}}, ids); err != nil {
		t.Fatalf("recovery refusal failed launch: %v", err)
	}
	if !strings.Contains(logLines.String(), "injected correction failure") || !strings.Contains(logLines.String(), "ghostty equalize refused") {
		t.Fatalf("recovery log does not name both failures: %q", logLines.String())
	}
}

func TestGhosttyCorrectionStallDoesNotRetryLargeProbe(t *testing.T) {
	ids := []string{"lead", "consultant-1"}
	fake := newFakeGhosttyGeometry(ids, 99*5.4, 5.4)
	backend := NewGhosttyBackend()
	backend.run, backend.ttyColumns = fake.run, fake.columns
	backend.sleep = func(context.Context, time.Duration) error { return nil }
	backend.logf = func(string, ...any) {}
	if err := backend.layoutCreatedTerminals(Placement{Layout: PlacementLayoutMain, Consultant: true, ConsultantNs: []int{1}}, ids); err != nil {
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

func TestGhosttyReadErrorAfterAcceptedResizeRestoresEvenSplit(t *testing.T) {
	ids := []string{"lead", "consultant-1"}
	fake := newFakeGhosttyGeometry(ids, 1200, 8)
	backend := NewGhosttyBackend()
	resizes := 0
	backend.run = func(ctx context.Context, args ...string) (string, error) {
		if args[0] == "resize-split" {
			resizes++
		}
		return fake.run(ctx, args...)
	}
	backend.ttyColumns = func(tty string) (int, error) {
		if resizes > 0 {
			return 0, errors.New("read after accepted resize")
		}
		return fake.columns(tty)
	}
	backend.sleep = func(context.Context, time.Duration) error { return nil }
	backend.logf = func(string, ...any) {}
	if err := backend.layoutCreatedTerminals(Placement{Layout: PlacementLayoutMain, Consultant: true, ConsultantNs: []int{1}}, ids); err != nil {
		t.Fatalf("post-resize read failure failed launch: %v", err)
	}
	lead, err := fake.columns("lead.tty")
	if err != nil {
		t.Fatal(err)
	}
	equalizes := 0
	for _, call := range fake.calls {
		if call[0] == "main-layout" {
			equalizes++
		}
	}
	if lead != 75 || equalizes != 2 {
		t.Fatalf("post-resize read failure: lead=%d equalizes=%d calls=%v", lead, equalizes, fake.calls)
	}
}

func TestGhosttyFinalReadErrorAfterAcceptedResizeRestoresEvenSplit(t *testing.T) {
	ids := []string{"lead", "consultant-1"}
	fake := newFakeGhosttyGeometry(ids, 1200, 8)
	backend := NewGhosttyBackend()
	backend.run = fake.run
	targetReads := 0
	backend.ttyColumns = func(tty string) (int, error) {
		cols, err := fake.columns(tty)
		if err != nil {
			return 0, err
		}
		if tty == "lead.tty" && math.Abs(float64(cols)-105) <= 1 {
			if targetReads >= 2 {
				return 0, errors.New("final read after accepted resize")
			}
			targetReads++
		}
		return cols, nil
	}
	backend.sleep = func(context.Context, time.Duration) error { return nil }
	var logLines strings.Builder
	backend.logf = func(format string, args ...any) { fmt.Fprintf(&logLines, format+"\n", args...) }
	if err := backend.layoutCreatedTerminals(Placement{Layout: PlacementLayoutMain, Consultant: true, ConsultantNs: []int{1}}, ids); err != nil {
		t.Fatalf("final read failure failed launch: %v", err)
	}
	lead, err := fake.columns("lead.tty")
	if err != nil {
		t.Fatal(err)
	}
	equalizes := 0
	for _, call := range fake.calls {
		if call[0] == "main-layout" {
			equalizes++
		}
	}
	if lead != 75 || equalizes != 2 || !strings.Contains(logLines.String(), "final read after accepted resize") {
		t.Fatalf("final read failure: lead=%d equalizes=%d log=%q calls=%v", lead, equalizes, logLines.String(), fake.calls)
	}
}

func TestGhosttyMainLayoutEqualizeRefusalDoesNotFailLaunch(t *testing.T) {
	ids := []string{"lead", "coder-1"}
	fake := newFakeGhosttyGeometry(ids, 1200, 8)
	backend := NewGhosttyBackend()
	backend.run = func(ctx context.Context, args ...string) (string, error) {
		if args[0] == "main-layout" {
			return "", errors.New("ghostty equalize refused")
		}
		return fake.run(ctx, args...)
	}
	backend.ttyColumns = fake.columns
	var logLines strings.Builder
	backend.logf = func(format string, args ...any) { fmt.Fprintf(&logLines, format+"\n", args...) }
	if err := backend.layoutCreatedTerminals(Placement{Layout: PlacementLayoutMain}, ids); err != nil {
		t.Fatalf("equalize refusal failed launch: %v", err)
	}
	if !strings.Contains(logLines.String(), "ghostty equalize refused") || !strings.Contains(logLines.String(), "retaining the split tree") {
		t.Fatalf("main-layout refusal log = %q", logLines.String())
	}
}
