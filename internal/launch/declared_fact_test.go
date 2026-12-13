package launch

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDeclaredFactLeaseCompatibilityAndValidation(t *testing.T) {
	for _, tt := range []struct {
		name      string
		fact      string
		writeFact bool
		want      string
	}{
		{name: "absent fact keeps legacy launch"},
		{name: "valid declared fact refuses launch", writeFact: true, want: "declared team record"},
		{name: "corrupt fact fails closed", fact: "{", want: "declared fact invalid"},
		{name: "wrong version fails closed", fact: `{"version":2,"team":"root"}`, want: "declared fact invalid"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir, root := openTestRoot(t)
			session := filepath.Base(root.Base())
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
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("AcquireLease error = %v, want %q", err, tt.want)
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
	if err == nil || !strings.Contains(err.Error(), "cannot verify the launch journal") {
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

func TestCheckDeclarationRecoveryRefusesOpenExecutionTicket(t *testing.T) {
	fixture := newExecutionFixture(t)
	ticket, _ := seedPendingCodexDaemonExecution(t, fixture, testLaunchNonce)
	lease, err := AcquireDeclarationLease(fixture.root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	path := ExecutionTicketPath(fixture.root.Base(), ticket.Handle)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	err = CheckDeclarationRecovery(fixture.root, lease, "alpha")
	if err == nil || !strings.Contains(err.Error(), "open executable launch ticket") || !strings.Contains(err.Error(), "amq cleanup --launch-execution codex") {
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
