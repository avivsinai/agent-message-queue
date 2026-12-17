package launch

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func seatAddConfig(session string, coderNs ...int) ProjectConfig {
	named, fresh := true, ResumeFresh
	cfg := ProjectConfig{Schema: ProjectConfigSchema, DefaultSession: session, Named: &named, Layout: LayoutIntent{Type: LayoutColumns},
		Agents: []ProjectAgentConfig{{Handle: session + "-lead", Adapter: "claude", Command: []string{"claude", "--model", "lead-model"}, Named: &named, ResumePolicy: fresh}}}
	for _, n := range coderNs {
		cfg.Agents = append(cfg.Agents, ProjectAgentConfig{Handle: sessionHandle(session, n), Adapter: "pi", Command: []string{"pi", "--model", "old-model"}, Named: &named, ResumePolicy: fresh})
	}
	return cfg
}

func sessionHandle(session string, n int) string {
	return sessionCoderHandle(session, n)
}

func seatAddBinding(session string, coderNs ...int) BindingRecord {
	binding := BindingRecord{Backend: LauncherGhostty, Resources: ResourceIdentitySet{Resources: []ResourceIdentity{{Agent: session + "-lead", OpaqueID: "lead"}}}}
	for _, n := range coderNs {
		binding.Resources.Resources = append(binding.Resources.Resources, ResourceIdentity{Agent: sessionHandle(session, n), OpaqueID: sessionHandle(session, n)})
	}
	return binding
}

func TestPlanSeatAddRetriesHeldWakeBeforeAnotherCoder(t *testing.T) {
	request := SeatAddRequest{
		Session: "alpha", Model: "new-model", Config: seatAddConfig("alpha", 1, 2, 3),
		Binding: seatAddBinding("alpha", 1, 2, 3), HasTeamRecord: true, RecordedCoders: 3,
		TicketHandles: []string{"alpha-lead", "alpha-1", "alpha-2", "alpha-3"},
	}
	request.Config.Agents[3].Command = []string{"pi", "--model", "new-model"}
	plan, err := PlanSeatAdd(request)
	if err != nil || plan.Agent.Handle != "alpha-4" {
		t.Fatalf("ordinary next add = %+v, %v", plan.Agent, err)
	}
	request.ExpectN = 3
	plan, err = PlanSeatAdd(request)
	if err != nil || plan.Agent.Handle != "alpha-3" || !plan.WakeOnly {
		t.Fatalf("explicit wake retry = %+v, %v", plan, err)
	}
	request.Model = "other-model"
	if _, err := PlanSeatAdd(request); err == nil || !strings.Contains(err.Error(), "--model new-model --expect-n 3") {
		t.Fatalf("mistyped wake-only model = %v", err)
	}
	request.Model = "new-model"
	request.ExpectN = 4
	plan, err = PlanSeatAdd(request)
	if err != nil || plan.Agent.Handle != "alpha-4" {
		t.Fatalf("deliberate next add = %+v, %v", plan.Agent, err)
	}
}

func TestPlanSeatAddContinuesIncompleteCoder(t *testing.T) {
	cfg := seatAddConfig("alpha", 1, 2, 3)
	cfg.Agents[3].Command = []string{"pi", "--model", "new-model"}
	request := SeatAddRequest{Session: "alpha", Model: "new-model", Config: cfg,
		Binding: seatAddBinding("alpha", 1, 2), HasTeamRecord: true, RecordedCoders: 2,
		TicketHandles: []string{"alpha-lead", "alpha-1", "alpha-2"}, ExpectN: 3}
	plan, err := PlanSeatAdd(request)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Agent.Handle != "alpha-3" || !reflect.DeepEqual(plan.Config.Agents, cfg.Agents) {
		t.Fatalf("retry changed the declaration: %+v", plan)
	}
}

func TestPlanSeatAddContinuesRecordedButUnboundCoder(t *testing.T) {
	cfg := seatAddConfig("alpha", 1, 2, 3)
	cfg.Agents[3].Command = []string{"pi", "--model", "new-model"}
	plan, err := PlanSeatAdd(SeatAddRequest{Session: "alpha", Model: "new-model", Config: cfg,
		Binding: seatAddBinding("alpha", 1, 2), HasTeamRecord: true, RecordedCoders: 3,
		TicketHandles: []string{"alpha-lead", "alpha-1", "alpha-2"}, ExpectN: 3})
	if err != nil || plan.Agent.Handle != "alpha-3" {
		t.Fatalf("post-record retry = %+v, %v", plan, err)
	}
}

func TestPlanSeatAddDeliberateSecondAddUsesNextNumber(t *testing.T) {
	cfg := seatAddConfig("alpha", 1, 2, 3)
	request := SeatAddRequest{Session: "alpha", Model: "new-model", Config: cfg,
		Binding: seatAddBinding("alpha", 1, 2, 3), HasTeamRecord: true, RecordedCoders: 3,
		TicketHandles: []string{"alpha-lead", "alpha-1", "alpha-2", "alpha-3"}, ExpectN: 4}
	plan, err := PlanSeatAdd(request)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Agent.Handle != "alpha-4" || len(plan.Config.Agents) != len(cfg.Agents)+1 {
		t.Fatalf("second add = %+v", plan)
	}
	if got := plan.Agent.Command; !slices.Equal(got, []string{"pi", "--model", "new-model"}) {
		t.Fatalf("command = %v", got)
	}
	if plan.Agent.ResumePolicy != ResumeFresh || plan.Agent.Worktree == nil || plan.Agent.Worktree.Path != ".worktrees/alpha-coder-4" {
		t.Fatalf("new coder = %+v", plan.Agent)
	}
}

func TestPlanSeatAddRefusesMultipleIncompleteCoders(t *testing.T) {
	request := SeatAddRequest{Session: "alpha", Model: "new-model", Config: seatAddConfig("alpha", 1, 2),
		Binding: seatAddBinding("alpha"), HasTeamRecord: true, RecordedCoders: 0, TicketHandles: []string{"alpha-lead"}}
	if _, err := PlanSeatAdd(request); err == nil || !strings.Contains(err.Error(), "multiple incomplete coders") {
		t.Fatalf("two incomplete coders = %v", err)
	}
}

func TestPlanSeatAddRefusesWorktreeCollision(t *testing.T) {
	request := SeatAddRequest{Session: "alpha", Model: "new-model", Config: seatAddConfig("alpha", 1, 2),
		Binding: seatAddBinding("alpha", 1, 2), HasTeamRecord: true, RecordedCoders: 2,
		TicketHandles: []string{"alpha-lead", "alpha-1", "alpha-2"}, Worktrees: []string{"alpha-coder-3"}}
	if _, err := PlanSeatAdd(request); err == nil || !strings.Contains(err.Error(), "alpha-coder-3") {
		t.Fatalf("worktree collision = %v", err)
	}
}

func TestPlanSeatAddNoRecordUsesHighestMailboxNumber(t *testing.T) {
	request := SeatAddRequest{Session: "alpha", Model: "new-model", Config: seatAddConfig("alpha", 1, 2),
		Binding: seatAddBinding("alpha", 1, 2), TicketHandles: []string{"alpha-lead", "alpha-1", "alpha-2"}, Mailboxes: []string{"alpha-3"}}
	plan, err := PlanSeatAdd(request)
	if err != nil || plan.Agent.Handle != "alpha-4" {
		t.Fatalf("no-record mailbox numbering = %+v, %v", plan, err)
	}
}

func TestPlanSeatAddMixedProvidersRequireProgram(t *testing.T) {
	cfg := seatAddConfig("alpha", 1, 2)
	cfg.Agents[2].Command = []string{"codex", "--model", "old-model"}
	cfg.Agents[2].Adapter = "codex"
	request := SeatAddRequest{Session: "alpha", Model: "new-model", Config: cfg,
		Binding: seatAddBinding("alpha", 1, 2), HasTeamRecord: true, RecordedCoders: 2,
		TicketHandles: []string{"alpha-lead", "alpha-1", "alpha-2"}, ExpectN: 3}
	if _, err := PlanSeatAdd(request); err == nil || !strings.Contains(err.Error(), "--program") {
		t.Fatalf("mixed providers = %v", err)
	}
}

func TestPlanSeatAddRefusesUsedPositionalNumber(t *testing.T) {
	request := SeatAddRequest{Session: "alpha", Model: "new-model", Config: seatAddConfig("alpha", 1),
		Binding: seatAddBinding("alpha", 1), HasTeamRecord: true, RecordedCoders: 1,
		TicketHandles: []string{"alpha-lead", "alpha-1"}, Mailboxes: []string{"alpha-2"}, ExpectN: 2}
	if _, err := PlanSeatAdd(request); err == nil {
		t.Fatal("used positional coder number was skipped")
	}
}

func TestPlanSeatAddRefusesUnsupportedLauncher(t *testing.T) {
	request := SeatAddRequest{Session: "alpha", Model: "new-model", Config: seatAddConfig("alpha", 1),
		Binding: BindingRecord{Backend: LauncherCMux}}
	if _, err := PlanSeatAdd(request); err == nil {
		t.Fatal("cmux was accepted")
	}
}

func TestPlanSeatAddStartsFirstCoderWithExplicitProgram(t *testing.T) {
	request := SeatAddRequest{Session: "alpha", Program: "pi", Model: "new-model", Config: seatAddConfig("alpha"),
		Binding: seatAddBinding("alpha"), HasTeamRecord: true, RecordedCoders: 0}
	plan, err := PlanSeatAdd(request)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Agent.Handle != "alpha-1" || !slices.Equal(plan.Agent.Command, []string{"pi", "--model", "new-model"}) {
		t.Fatalf("first coder = %+v", plan.Agent)
	}
}

func TestPlanSeatAddExpectNRefusesDifferentSelection(t *testing.T) {
	request := SeatAddRequest{Session: "alpha", Model: "new-model", Config: seatAddConfig("alpha", 1),
		Binding: seatAddBinding("alpha", 1), HasTeamRecord: true, RecordedCoders: 1,
		TicketHandles: []string{"alpha-lead", "alpha-1"}, ExpectN: 3}
	if _, err := PlanSeatAdd(request); err == nil {
		t.Fatal("expected N=3 accepted selected N=2")
	}
}
