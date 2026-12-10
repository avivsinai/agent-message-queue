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
	handles := make([]string, len(plan.Agents))
	consultantNs := make([]int, 0, 2)
	for i, agent := range plan.Agents {
		handles[i] = agent.Handle
		if i > 0 && i < 3 {
			consultantNs = append(consultantNs, i)
		}
	}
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
	for _, call := range fake.ops() {
		if call[0] == "split" {
			got = append(got, call[1]+" "+call[3])
		}
		if call[0] == "main-layout" {
			t.Fatal("consultant layout called window-wide equalize_splits")
		}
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
	ids        []string
	widths     map[string]float64
	cellPoints float64
	calls      [][]string
	afterLead  int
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
	return int(width), nil
}

func (f *fakeGhosttyGeometry) run(_ context.Context, args ...string) (string, error) {
	f.calls = append(f.calls, append([]string(nil), args...))
	switch args[0] {
	case "terminal-tty":
		return args[1] + ".tty", nil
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
	for _, consultants := range []int{1, 2, 3, 4} {
		for _, totalPoints := range []float64{600, 1200, 2400, 3600} {
			for _, cellPoints := range []float64{6, 7, 8, 9, 10, 11, 12} {
				t.Run(fmt.Sprintf("n%d/size%.0f/cell%.0f", consultants, totalPoints, cellPoints), func(t *testing.T) {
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
					if err := validateConsultantWidth(int(totalColumns), consultants); err != nil {
						for _, call := range fake.calls {
							if call[0] == "resize-split" || call[0] == "main-layout" {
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
					moves := make(map[string]int)
					for _, call := range fake.calls {
						if call[0] == "main-layout" {
							t.Fatal("consultant ratio called equalize_splits")
						}
						if call[0] == "resize-split" {
							moves[call[1]]++
						}
					}
					for id, count := range moves {
						if count > 3 {
							t.Errorf("%s used %d resize moves, want at most 3", id, count)
						}
					}
				})
			}
		}
	}
}

func TestGhosttyConsultantGeometryFailureKeepsTree(t *testing.T) {
	for _, test := range []struct {
		name       string
		readError  bool
		wantMoves  int
		wantLogBit string
	}{
		{name: "tty read fails", readError: true, wantLogBit: "read denied"},
		{name: "probe does not settle", wantMoves: 1, wantLogBit: "did not settle"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ids := []string{"lead", "consultant-1"}
			fake := newFakeGhosttyGeometry(ids, 1200, 8)
			before := make(map[string]float64, len(fake.widths))
			for id, width := range fake.widths {
				before[id] = width
			}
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
			if !reflect.DeepEqual(fake.widths, before) {
				t.Fatalf("geometry failure changed widths: before %v, after %v", before, fake.widths)
			}
			moves := 0
			for _, call := range fake.calls {
				if call[0] == "main-layout" {
					t.Fatal("geometry failure called window-wide equalize_splits")
				}
				if call[0] == "resize-split" {
					moves++
				}
			}
			if moves != test.wantMoves {
				t.Fatalf("resize moves = %d, want %d; calls %v", moves, test.wantMoves, fake.calls)
			}
			if !strings.Contains(logLines.String(), "retaining the split tree") || !strings.Contains(logLines.String(), test.wantLogBit) {
				t.Fatalf("geometry failure log = %q, want %q", logLines.String(), test.wantLogBit)
			}
		})
	}
}
