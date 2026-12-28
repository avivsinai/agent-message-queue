package permlearn

import (
	"bytes"
	"errors"
	"testing"
	"time"
)

func localWriteDecision(key PatternKey, channel string, question *Question) Decision {
	return Decision{Key: key, Kind: KindWrite, AutoAllowRule: question.AutoAllowRule,
		At: question.PublishedAt.Add(time.Second), Proof: OwnerProof{
			Channel: channel, QuestionID: question.ID, QuestionDigest: question.Digest,
			OptionLabel: WriteDecisionLabel(),
		}}
}

func setupLocalWriteQuestion(t *testing.T, name string) (*Store, PatternKey, Question) {
	t.Helper()
	store, key, question := setupPhoneRecord(t, name)
	question.AutoAllowRule = "Running Bash with exactly `go test` in project `/work/project` is allowed: the owner approved this exact action."
	question.SettingsPath = "/work/home/.claude/settings.json"
	question.SettingsIdentity = &AutoAllowFileIdentity{Exists: false}
	publishTestQuestion(t, store, key, question)
	return store, key, *question
}

func TestStoreBoardWriteProofShape(t *testing.T) {
	store, key, question := setupLocalWriteQuestion(t, "local-write-board")
	decision := localWriteDecision(key, "board", &question)
	if err := store.Record(decision); err != nil {
		t.Fatal(err)
	}
	seen, ok, err := store.Seen(key)
	if err != nil || !ok || seen.Kind != KindWrite || seen.Proof.Channel != "board" || seen.AutoAllowRule != question.AutoAllowRule {
		t.Fatalf("seen = %+v, %t, %v", seen, ok, err)
	}
	if err := store.Record(decision); err != nil {
		t.Fatalf("identical replay: %v", err)
	}
}

// Bead agent-message-queue-e4lw.1 review finding: decision recording must recheck authorization inside state.lock.
func TestStoreBoardWritePostLockClock(t *testing.T) {
	store, key, question := setupLocalWriteQuestion(t, "local-write-post-lock")
	decision := localWriteDecision(key, "board", &question)
	before := stateBytes(t, store)
	expired := errors.New("expired after lock wait")
	if err := store.Record(decision, func() (time.Time, error) { return time.Time{}, expired }); !errors.Is(err, expired) {
		t.Fatalf("post-lock refusal = %v", err)
	}
	if after := stateBytes(t, store); !bytes.Equal(before, after) {
		t.Fatal("post-lock refusal changed state")
	}
	fresh := question.PublishedAt.Add(3 * time.Second)
	if err := store.Record(decision, func() (time.Time, error) { return fresh, nil }); err != nil {
		t.Fatal(err)
	}
	seen, ok, err := store.Seen(key)
	if err != nil || !ok || !seen.At.Equal(fresh) {
		t.Fatalf("post-lock decision time = %s, want %s (%t, %v)", seen.At, fresh, ok, err)
	}
}

func TestStoreTerminalWriteProofRefused(t *testing.T) {
	t.Run("record", func(t *testing.T) {
		store, key, question := setupLocalWriteQuestion(t, "local-write-terminal-record")
		before := stateBytes(t, store)
		if err := store.Record(localWriteDecision(key, "terminal", &question)); !errors.Is(err, ErrInvalidDecision) {
			t.Fatalf("terminal write = %v", err)
		}
		if after := stateBytes(t, store); !bytes.Equal(before, after) {
			t.Fatal("terminal write changed state")
		}
	})
	t.Run("load", func(t *testing.T) {
		store, key, question := setupLocalWriteQuestion(t, "local-write-terminal-load")
		if err := store.Record(localWriteDecision(key, "board", &question)); err != nil {
			t.Fatal(err)
		}
		data := bytes.Replace(stateBytes(t, store), []byte(`"channel":"board"`), []byte(`"channel":"terminal"`), 1)
		if bytes.Equal(data, stateBytes(t, store)) {
			t.Fatal("could not make the terminal-proof fixture")
		}
		if _, err := store.root.WriteFileAtomic(recordStateDir, "state.json", data, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readRecordedState(store.root); !errors.Is(err, ErrInvalidDecision) {
			t.Fatalf("terminal write load = %v", err)
		}
	})
}
