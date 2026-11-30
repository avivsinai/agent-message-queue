package launch

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// TestGhosttyMissingSeatRefusalNamesSeatsAndCommand is the happy path of the
// Ghostty recovery refusal through Reconcile. Inspect has already validated
// the binding, nonce, and context when the remedy is derived.
func TestGhosttyMissingSeatRefusalNamesSeatsAndCommand(t *testing.T) {
	_, fake, request, binding := seedGhosttyMissingSeatRefusal(t)
	fake.windows[0].terminals = fake.windows[0].terminals[:1]
	writeGhosttyMissingSeatBinding(t, request, binding)
	before, err := LoadBinding(request.Root)
	if err != nil {
		t.Fatal(err)
	}
	beforeOps := len(fake.ops())
	got, err := Reconcile(request)
	if err != nil {
		t.Fatal(err)
	}
	if got.AggregateCode != 6 || got.Outcome != OutcomeActionRequired || got.Reason != "inspect_unknown" {
		t.Fatalf("result = %#v, want exact inspect_unknown action-required", got)
	}
	windowID, _, err := parseGhosttyWindowResource(binding)
	if err != nil {
		t.Fatal(err)
	}
	wantCommand := "cd " + shellQuote(request.ProjectRoot) + " && amq launch --session " + shellQuote(request.Session) + " --launcher ghostty"
	for _, part := range []string{"missing seat(s) codex", windowID, "let surviving seats finish their turns, close this window", wantCommand} {
		if !strings.Contains(got.Remedy, part) {
			t.Fatalf("remedy = %q, want %q", got.Remedy, part)
		}
	}
	if strings.Contains(got.Remedy, "missing seat(s) claude") {
		t.Fatalf("remedy blames the surviving seat: %q", got.Remedy)
	}
	after, err := LoadBinding(request.Root)
	if err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("binding changed: before=%#v after=%#v err=%v", before, after, err)
	}
	if _, present, err := loadOptionalJournal(request.Root); err != nil || present {
		t.Fatalf("journal appeared: present=%v err=%v", present, err)
	}
	if _, err := LoadExecutionTicket(request.Root, "codex"); err == nil {
		t.Fatal("execution ticket appeared for the missing seat")
	}
	for _, op := range fake.ops()[beforeOps:] {
		switch op[0] {
		case "version", "list-windows", "window-terminals":
		default:
			t.Fatalf("refusal mutated backend with op %v", op)
		}
	}
}

// Regression rows from codex's o7g5-remedy review: a remedy is valid only on
// the same successful inspection that validated nonce and context.
func TestGhosttyMissingSeatRemedyRequiresValidatedInspection(t *testing.T) {
	for _, kind := range []string{"mismatched nonce", "failed inventory"} {
		t.Run(kind, func(t *testing.T) {
			backend, fake, request, binding := seedGhosttyMissingSeatRefusal(t)
			fake.windows[0].terminals = fake.windows[0].terminals[:1]
			switch kind {
			case "mismatched nonce":
				binding.LaunchNonce = "019c5a10-75d8-7eef-8db7-5ee77f70a111"
			case "failed inventory":
				original := backend.run
				failNext := true
				backend.run = func(ctx context.Context, args ...string) (string, error) {
					if args[0] == "window-terminals" && failNext {
						failNext = false
						return "", errors.New("inventory temporarily unreadable")
					}
					return original(ctx, args...)
				}
			}
			writeGhosttyMissingSeatBinding(t, request, binding)
			got, err := Reconcile(request)
			if err != nil || got.AggregateCode != 6 || got.Reason != "inspect_unknown" || got.Remedy != "" {
				t.Fatalf("unverified inspection acquired remedy: got=%+v err=%v", got, err)
			}
		})
	}
}

// Regression rows from codex's o7g5-inventory review: a listed window that
// disappears before its inventory call, or repeated ids in that inventory,
// does not establish a unique live strict subset.
func TestGhosttyMissingSeatRemedyRequiresLiveUnambiguousInventory(t *testing.T) {
	for _, kind := range []string{"closed after listing", "duplicate terminal"} {
		t.Run(kind, func(t *testing.T) {
			backend, fake, request, binding := seedGhosttyMissingSeatRefusal(t)
			writeGhosttyMissingSeatBinding(t, request, binding)
			survivor := fake.windows[0].terminals[0]
			original := backend.run
			backend.run = func(ctx context.Context, args ...string) (string, error) {
				if args[0] != "window-terminals" {
					return original(ctx, args...)
				}
				if kind == "closed after listing" {
					fake.windows = nil
					return original(ctx, args...)
				}
				return survivor + "," + survivor, nil
			}
			got, err := Reconcile(request)
			if err != nil || got.AggregateCode != 6 || got.Reason != "inspect_unknown" || got.Remedy != "" {
				t.Fatalf("ambiguous inventory acquired remedy: got=%+v err=%v", got, err)
			}
		})
	}
}

// Regression rows from codex's bound-inventory review: two bound terminals
// with one normalized identity, or one handle attached to two terminals,
// cannot identify a unique missing seat.
func TestGhosttyMissingSeatRemedyRequiresUniqueBoundSeats(t *testing.T) {
	for _, kind := range []string{"same handle in two terminals", "same terminal for two handles"} {
		t.Run(kind, func(t *testing.T) {
			_, fake, request, binding := seedGhosttyMissingSeatRefusal(t)
			for i, resource := range binding.Resources.Resources {
				if resource.Agent != "codex" {
					continue
				}
				if kind == "same handle in two terminals" {
					binding.Resources.Resources[i].Agent = "claude"
				} else {
					id := ghosttyTerminalPrefix + "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA"
					binding.Resources.Resources[i].OpaqueID = id
					binding.Resources.Resources = append(binding.Resources.Resources, ResourceIdentity{OpaqueID: strings.ToLower(id), Agent: "spare"})
				}
				break
			}
			fake.windows[0].terminals = fake.windows[0].terminals[:1]
			writeGhosttyMissingSeatBinding(t, request, binding)
			got, err := Reconcile(request)
			if err != nil || got.AggregateCode != 6 || got.Reason != "inspect_unknown" || got.Remedy != "" {
				t.Fatalf("ambiguous persisted binding acquired a close-window remedy: %q err=%v", got.Remedy, err)
			}
		})
	}
}

func seedGhosttyMissingSeatRefusal(t *testing.T) (*GhosttyBackend, *fakeGhostty, ReconcileRequest, BindingRecord) {
	t.Helper()
	backend, fake := newFakeGhosttyBackend(t)
	request := reconcileFixture(t, backend)
	request.Root = tmuxTestRoot(t, "claude", "codex")
	request.AMQPath = writeGhosttySleepAMQ(t)
	request.HostIdentity = backend.Detect().HostIdentity
	plan := ghosttyTestPlan(request.ProjectRoot, "019c5a10-75d8-7eef-8db7-5ee77f70a100")
	created, err := backend.Create(CreateRequest{ProjectRoot: request.ProjectRoot, Session: request.Session, Plan: plan, AMQPath: request.AMQPath, Root: request.Root})
	if err != nil {
		t.Fatal(err)
	}
	return backend, fake, request, created.Binding
}

func writeGhosttyMissingSeatBinding(t *testing.T, request ReconcileRequest, binding BindingRecord) {
	t.Helper()
	lease, err := AcquireLease(request.Root, binding.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteBinding(request.Root, lease, binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
}
