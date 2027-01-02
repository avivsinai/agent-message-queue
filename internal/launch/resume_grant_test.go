package launch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

type resumeGrantVerifierFunc func(ResumeGrant, time.Time) (bool, error)

func (f resumeGrantVerifierFunc) VerifyResumeGrant(grant ResumeGrant, now time.Time) (bool, error) {
	return f(grant, now)
}

func testResumeGrant(now time.Time) ResumeGrant {
	return ResumeGrant{
		CurrentDigest: "sha256:" + strings.Repeat("a", 64), Session: "collab",
		ActionID: "A-01234567-89abcdefabcd", SignedDigest: strings.Repeat("b", 64),
		CredentialID: "credential-one", KeyFingerprint: strings.Repeat("c", 64), CreatedAt: now,
		Assertion: SavedAssertion{Option: "Approve", Challenge: "AQID", Nonce: strings.Repeat("e", 64), Origin: "http://localhost:1234", ClientData: "BAUG", Authenticator: "BwgJ", Signature: "CgsM"},
	}
}

func TestResumeGrantRoundTripReplacementAndMode(t *testing.T) {
	store, _ := trustFixture(t)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	grant := testResumeGrant(now)
	if err := store.ReplaceResumeGrant(grant); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(filepath.Dir(store.Path()), "resume-grant.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("grant mode = %04o", info.Mode().Perm())
	}
	calls := 0
	verifier := resumeGrantVerifierFunc(func(got ResumeGrant, _ time.Time) (bool, error) {
		calls++
		return got.ActionID == grant.ActionID && got.ProjectIdentity == store.projectIdentity && got.Version == 1, nil
	})
	ok, _, err := store.AuthorizeResumeGrant(grant.CurrentDigest, grant.Session, now.Add(6*24*time.Hour), verifier)
	if !ok || err != nil || calls != 1 {
		t.Fatalf("AuthorizeResumeGrant = %t, %v, calls=%d", ok, err, calls)
	}

	replacement := grant
	replacement.ActionID = "A-11234567-89abcdefabcd"
	replacement.CreatedAt = now.Add(time.Hour)
	if err := store.ReplaceResumeGrant(replacement); err != nil {
		t.Fatal(err)
	}
	ok, _, err = store.AuthorizeResumeGrant(replacement.CurrentDigest, replacement.Session, replacement.CreatedAt, verifier)
	if ok || err != nil {
		t.Fatalf("older approval remained usable: ok=%t err=%v", ok, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved ResumeGrant
	if err := json.Unmarshal(raw, &saved); err != nil || saved.ActionID != replacement.ActionID {
		t.Fatalf("replacement = %+v, %v", saved, err)
	}
}

func TestResumeGrantRefusesMismatchExpiryAndFailedProof(t *testing.T) {
	store, _ := trustFixture(t)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	grant := testResumeGrant(now)
	if err := store.ReplaceResumeGrant(grant); err != nil {
		t.Fatal(err)
	}
	calls := 0
	verifier := resumeGrantVerifierFunc(func(ResumeGrant, time.Time) (bool, error) { calls++; return true, nil })
	for _, test := range []struct {
		name, digest, session string
		at                    time.Time
	}{
		{name: "changed digest", digest: "sha256:" + strings.Repeat("d", 64), session: grant.Session, at: now},
		{name: "other team", digest: grant.CurrentDigest, session: "other", at: now},
		{name: "seven days", digest: grant.CurrentDigest, session: grant.Session, at: now.Add(7 * 24 * time.Hour)},
		{name: "future grant", digest: grant.CurrentDigest, session: grant.Session, at: now.Add(-time.Second)},
	} {
		t.Run(test.name, func(t *testing.T) {
			ok, _, err := store.AuthorizeResumeGrant(test.digest, test.session, test.at, verifier)
			if ok || err != nil {
				t.Fatalf("AuthorizeResumeGrant = %t, %v", ok, err)
			}
		})
	}
	if calls != 0 {
		t.Fatalf("proof checked after a basic mismatch %d times", calls)
	}
	ok, _, err := store.AuthorizeResumeGrant(grant.CurrentDigest, grant.Session, now,
		resumeGrantVerifierFunc(func(ResumeGrant, time.Time) (bool, error) { return false, nil }))
	if ok || err != nil {
		t.Fatalf("failed proof = %t, %v", ok, err)
	}
	wantErr := errors.New("registry unavailable")
	_, _, err = store.AuthorizeResumeGrant(grant.CurrentDigest, grant.Session, now,
		resumeGrantVerifierFunc(func(ResumeGrant, time.Time) (bool, error) { return false, wantErr }))
	if !errors.Is(err, wantErr) {
		t.Fatalf("registry error = %v", err)
	}
}

func TestResumeGrantEndsWhenTrustIsReplacedOrRemoved(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*TrustStore) error
	}{
		{name: "replace", mutate: func(store *TrustStore) error {
			return store.Replace(TrustRecord{SemanticDigest: "sha256:" + strings.Repeat("f", 64)})
		}},
		{name: "remove", mutate: func(store *TrustStore) error { return store.remove() }},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, _ := trustFixture(t)
			now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
			grant := testResumeGrant(now)
			if err := store.ReplaceResumeGrant(grant); err != nil {
				t.Fatal(err)
			}
			if err := test.mutate(store); err != nil {
				t.Fatal(err)
			}
			ok, _, err := store.AuthorizeResumeGrant(grant.CurrentDigest, grant.Session, now,
				resumeGrantVerifierFunc(func(ResumeGrant, time.Time) (bool, error) { return true, nil }))
			if ok || err != nil {
				t.Fatalf("old grant after trust %s = %t, %v", test.name, ok, err)
			}
		})
	}
}

func TestResumeGrantReadIsBoundedAndNamesItsModeError(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	verifier := resumeGrantVerifierFunc(func(ResumeGrant, time.Time) (bool, error) { return true, nil })
	t.Run("too large", func(t *testing.T) {
		store, _ := trustFixture(t)
		if err := os.MkdirAll(filepath.Dir(store.Path()), 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(filepath.Dir(store.Path()), "resume-grant.json")
		if err := os.WriteFile(path, make([]byte, resumeGrantFileLimit+1), 0o600); err != nil {
			t.Fatal(err)
		}
		_, _, err := store.AuthorizeResumeGrant(testResumeGrant(now).CurrentDigest, "collab", now, verifier)
		if !errors.Is(err, fsq.ErrTooLarge) {
			t.Fatalf("oversized grant error = %v", err)
		}
	})
	t.Run("mode", func(t *testing.T) {
		store, _ := trustFixture(t)
		grant := testResumeGrant(now)
		if err := store.ReplaceResumeGrant(grant); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(filepath.Dir(store.Path()), "resume-grant.json")
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		_, _, err := store.AuthorizeResumeGrant(grant.CurrentDigest, grant.Session, now, verifier)
		if err == nil || !strings.Contains(err.Error(), "resume grant permissions") {
			t.Fatalf("grant mode error = %v", err)
		}
	})
}

func TestWriteResumeGrantRequiresDigest(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	project, sessionRoot := t.TempDir(), filepath.Join(t.TempDir(), "collab")
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	declarationDigest := "sha256:" + strings.Repeat("d", 64)
	run := func(context.Context, string, []string) ([]byte, error) {
		return json.Marshal(ReconcileResult{DeclarationDigest: declarationDigest})
	}
	grant := testResumeGrant(now)
	if err := WriteResumeGrant(t.Context(), grant, project, sessionRoot, declarationDigest, run); err == nil {
		t.Fatal("a dry-run without a digest wrote a grant")
	}
	stateDir, err := DefaultLaunchStateDir()
	if err != nil {
		t.Fatal(err)
	}
	store, err := OpenSessionTrustStore(stateDir, project, "", sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(store.Path()), resumeGrantFilename)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("grant exists after refusal: %v", err)
	}
}

func TestResumeGrantRefusesForeignProjectAndMissingFile(t *testing.T) {
	store, _ := trustFixture(t)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	verifier := resumeGrantVerifierFunc(func(ResumeGrant, time.Time) (bool, error) { return true, nil })
	ok, _, err := store.AuthorizeResumeGrant(testResumeGrant(now).CurrentDigest, "collab", now, verifier)
	if ok || err != nil {
		t.Fatalf("missing grant = %t, %v", ok, err)
	}
	grant := testResumeGrant(now)
	grant.Version, grant.ProjectIdentity = 1, "another-project"
	raw, err := json.Marshal(grant)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(store.Path()), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(filepath.Dir(store.Path()), "resume-grant.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	ok, _, err = store.AuthorizeResumeGrant(grant.CurrentDigest, grant.Session, now, verifier)
	if ok || err != nil || store.projectIdentity == grant.ProjectIdentity {
		t.Fatalf("foreign project = %t, %v", ok, err)
	}
}
