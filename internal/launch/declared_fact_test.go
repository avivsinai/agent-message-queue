package launch

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestDeclaredFactLeaseCompatibilityAndValidation(t *testing.T) {
	for _, tt := range []struct {
		name      string
		fact      string
		writeFact bool
		want      string
	}{
		{name: "absent fact keeps legacy launch"},
		{name: "valid declared fact refuses launch", writeFact: true, want: "declared team record; close it with CLOSE or launch"},
		{name: "corrupt fact fails closed", fact: "{", want: "declared fact invalid"},
		{name: "wrong version fails closed", fact: `{"version":2,"team":"root"}`, want: "declared fact invalid"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir, root := openTestRoot(t)
			session := filepath.Base(root.Base())
			var logs bytes.Buffer
			if tt.name == "absent fact keeps legacy launch" {
				previous := log.Writer()
				log.SetOutput(&logs)
				defer log.SetOutput(previous)
			}
			if tt.writeFact {
				lease, err := AcquireDeclarationLease(root, "")
				if err != nil {
					t.Fatal(err)
				}
				if err := WriteDeclaredFact(root, lease, session); err != nil {
					t.Fatal(err)
				}
				if err := lease.Release(); err != nil {
					t.Fatal(err)
				}
			}
			fact := strings.ReplaceAll(tt.fact, `"root"`, `"`+session+`"`)
			if fact != "" {
				if err := os.MkdirAll(filepath.Join(dir, "meta", "launch"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, DeclaredFactPath), []byte(fact), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			lease, err := AcquireLease(root, "")
			if tt.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				if err := lease.Release(); err != nil {
					t.Fatal(err)
				}
				if logs.Len() != 0 {
					t.Fatalf("ordinary legacy launch logged %q", logs.String())
				}
				return
			}
			want := strings.ReplaceAll(tt.want, "CLOSE", "amq team close --root "+shellQuote(filepath.Dir(root.Base()))+" "+session)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("AcquireLease error = %v, want %q", err, want)
			}
			if tt.fact != "" {
				after, readErr := os.ReadFile(filepath.Join(dir, DeclaredFactPath))
				if readErr != nil || string(after) != fact {
					t.Fatalf("fact changed after refusal: %q, %v", after, readErr)
				}
			}
		})
	}
}

func TestDeclaredReservationMapsSeatRefusal(t *testing.T) {
	_, root := openTestRoot(t)
	if err := WriteDeclaredReservation(root, "collab"); err != nil {
		t.Fatal(err)
	}
	err := CheckDeclaredReservation(root, "collab")
	if !errors.Is(err, ErrDeclaredReservation) {
		t.Fatalf("reservation error type = %v", err)
	}
	want := "session collab is reserved by a declared team; launch into a new session"
	if reason := seatLeaseErrorReason(err); reason != "session_declared" {
		t.Fatalf("seat reason = %q", reason)
	}
	if remedy := seatLeaseErrorRemedy(err); remedy != want {
		t.Fatalf("seat remedy = %q", remedy)
	}
}

func TestCheckDeclarationRecoveryRefusesUnresolvedJournal(t *testing.T) {
	backend := &reconcileBackend{name: "test", inspect: InspectAbsent}
	request := reconcileFixture(t, backend)
	nonce := "019c8a2f-2b13-7000-8000-000000000019"
	plan, agents, conversations := journalFixturePlan(nonce)
	digest, err := plan.SemanticDigest()
	if err != nil {
		t.Fatal(err)
	}
	record, err := NewLaunchJournal(request, backend.name, backend.Detect(), plan, digest, nonce, agents, conversations, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	lease, err := AcquireDeclarationLease(request.Root, nonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteJournal(request.Root, lease, record); err != nil {
		t.Fatal(err)
	}
	path := JournalPath(request.Root.Base())
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	err = CheckDeclarationRecovery(request.Root, lease, "alpha")
	if err == nil || !strings.Contains(err.Error(), "unresolved launch journal") || !strings.Contains(err.Error(), "amq cleanup --launch-journal") {
		t.Fatalf("recovery error = %v", err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("journal changed after refusal: %v", err)
	}
}

func TestCheckDeclarationRecoveryRefusesUnreadableJournal(t *testing.T) {
	_, root := openTestRoot(t)
	lease, err := AcquireDeclarationLease(root, "")
	if err != nil {
		t.Fatal(err)
	}
	path := JournalPath(root.Base())
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = CheckDeclarationRecovery(root, lease, "root")
	if err == nil || !strings.Contains(err.Error(), "declare the fleet in a new session") || strings.Contains(err.Error(), "cleanup --launch-journal") {
		t.Fatalf("recovery error = %v", err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != "{" {
		t.Fatalf("unreadable journal changed: %q, %v", after, err)
	}
}

func quotedExecutionFixture(t *testing.T) executionFixture {
	t.Helper()
	fixture := newExecutionFixture(t)
	if err := fixture.root.Close(); err != nil {
		t.Fatal(err)
	}
	moved := fixture.project + " o'q"
	if err := os.Rename(fixture.project, moved); err != nil {
		t.Fatal(err)
	}
	fixture.project = moved
	fixture.session = filepath.Join(moved, "session")
	fixture.cwd = filepath.Join(moved, "work")
	identity, err := fsq.SnapshotDeliveryRoot(fixture.session)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(fixture.session, identity)
	if err != nil {
		t.Fatal(err)
	}
	fixture.root = root
	t.Cleanup(func() { _ = root.Close() })
	return fixture
}

func TestCheckDeclarationRecoveryOffersCleanupForReadableInvalidJournal(t *testing.T) {
	_, root := openTestRoot(t)
	lease, err := AcquireDeclarationLease(root, "")
	if err != nil {
		t.Fatal(err)
	}
	path := JournalPath(root.Base())
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = CheckDeclarationRecovery(root, lease, "root")
	if err == nil || !strings.Contains(err.Error(), "cleanup --launch-journal") || strings.Contains(err.Error(), "new session") {
		t.Fatalf("recovery error = %v", err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != "{}" {
		t.Fatalf("readable invalid journal changed: %q, %v", after, err)
	}
}

func TestCheckDeclarationRecoveryRefusesOpenExecutionTicket(t *testing.T) {
	fixture := quotedExecutionFixture(t)
	ticket, _ := seedPendingCodexDaemonExecution(t, fixture, testLaunchNonce)
	ticket.State, ticket.Reason = ExecutionIdentityRequested, "interrupted before identity acquisition"
	writeLease, err := AcquireDeclarationLease(fixture.root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeLease.LockHandles(ticket.Handle); err != nil {
		t.Fatal(err)
	}
	if err := WriteExecutionTicket(fixture.root, writeLease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := writeLease.Release(); err != nil {
		t.Fatal(err)
	}
	lease, err := AcquireDeclarationLease(fixture.root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	path := ExecutionTicketPath(fixture.root.Base(), ticket.Handle)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, inspectErr := InspectExecutionCleanup(fixture.root, ticket.Handle); inspectErr != nil {
		t.Fatalf("cleanup inspection = %v", inspectErr)
	}
	err = CheckDeclarationRecovery(fixture.root, lease, "alpha")
	if err == nil || !strings.Contains(err.Error(), "open executable launch ticket") || !strings.Contains(err.Error(), "amq cleanup --launch-execution codex") || !strings.Contains(err.Error(), "--dry-run") || !strings.Contains(err.Error(), shellQuote(fixture.root.Base())) {
		t.Fatalf("recovery error = %v", err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("execution ticket changed after refusal: %v", err)
	}
}

func TestCheckDeclarationRecoveryNamesNewSessionWhenCleanupCannotRemoveState(t *testing.T) {
	for _, kind := range []string{"claude ticket", "unreadable ticket", "non-ticket entry"} {
		t.Run(kind, func(t *testing.T) {
			fixture := quotedExecutionFixture(t)
			evidence := filepath.Join(fixture.session, executionDirectory, "claude.json")
			switch kind {
			case "claude ticket":
				ticket := mustExecutionTicket(t, fixture, testLaunchNonce)
				writeLease, err := AcquireDeclarationLease(fixture.root, testLaunchNonce)
				if err != nil {
					t.Fatal(err)
				}
				if err := writeLease.LockHandles(ticket.Handle); err != nil {
					t.Fatal(err)
				}
				if err := WriteExecutionTicket(fixture.root, writeLease, ticket); err != nil {
					t.Fatal(err)
				}
				if err := writeLease.Release(); err != nil {
					t.Fatal(err)
				}
			case "unreadable ticket":
				if err := os.MkdirAll(filepath.Dir(evidence), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(evidence, []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "non-ticket entry":
				evidence = filepath.Join(fixture.session, executionDirectory, ".tmp-123")
				if err := os.MkdirAll(filepath.Dir(evidence), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(evidence, []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadFile(evidence)
			if err != nil {
				t.Fatal(err)
			}
			lease, err := AcquireDeclarationLease(fixture.root, "")
			if err != nil {
				t.Fatal(err)
			}
			err = CheckDeclarationRecovery(fixture.root, lease, "alpha")
			if err == nil || !strings.Contains(err.Error(), "declare the fleet in a new session") || strings.Contains(err.Error(), "cleanup --launch-execution") || strings.Contains(err.Error(), "amq launch close") {
				t.Fatalf("recovery error = %v", err)
			}
			if kind == "claude ticket" && !strings.Contains(err.Error(), "for claude (state pending)") {
				t.Fatalf("Claude recovery error = %v", err)
			}
			if err := lease.Release(); err != nil {
				t.Fatal(err)
			}
			after, err := os.ReadFile(evidence)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("recovery evidence changed after refusal: %v", err)
			}
		})
	}
}

func TestDeclaredFactReleaseAfterInvalidRead(t *testing.T) {
	dir, root := openTestRoot(t)
	if err := os.MkdirAll(filepath.Join(dir, "meta", "launch"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, DeclaredFactPath), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireLease(root, ""); err == nil {
		t.Fatal("invalid fact was accepted")
	}
	lease, err := AcquireDeclarationLease(root, "")
	if err != nil {
		t.Fatalf("refusal retained the launch lease: %v", err)
	}
	if err := lease.Release(); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}
