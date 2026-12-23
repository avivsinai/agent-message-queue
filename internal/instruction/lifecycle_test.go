package instruction

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type lifecycleInput struct {
	EventID    string
	Words      string
	ObservedAt time.Time
}

func newLifecycleRecord(t *testing.T, words string) (ownerFixture, lifecycleInput) {
	t.Helper()
	fixture := newOwnerFixture(t, format.KindEvent, words)
	fixture.capture(t)
	observed, err := time.Parse(time.RFC3339Nano, fixture.msg.Header.Created)
	if err != nil {
		t.Fatal(err)
	}
	return fixture, lifecycleInput{EventID: testMessageID, Words: words, ObservedAt: observed}
}

func addLifecycleRecord(t *testing.T, fixture ownerFixture, id, words string, observed time.Time) lifecycleInput {
	t.Helper()
	base, err := Lookup(fixture.root, "", fixture.msg.Header.ID)
	if err != nil || base.Capture == nil {
		t.Fatalf("base fixture has no capture proof: %v", err)
	}
	proof := *base.Capture
	proof.CapturedAt = observed.UTC().Format(time.RFC3339Nano)
	proof.BodySHA256 = Digest(words)
	proof.Source.EventID = id
	message := format.Message{Header: fixture.msg.Header, Body: words}
	message.Header.ID = id
	message.Header.Created = proof.CapturedAt
	message.Header.Context = map[string]any{CaptureContext: proof}
	data, err := message.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.root.WriteFileAtomic(filepath.Join("agents", thread.HumanHandle, "outbox", "sent"), id+".md", data, 0o600); err != nil {
		t.Fatal(err)
	}
	record, err := Lookup(fixture.root, "", id)
	if err != nil || !record.Verify().OwnerVerified {
		t.Fatalf("added capture proof = %#v, %v", record, err)
	}
	return lifecycleInput{EventID: id, Words: words, ObservedAt: observed}
}

func promotedFixture(t *testing.T, actor, assignee string) (*fsq.DeliveryRoot, lifecycleInput, Action, Lifecycle) {
	t.Helper()
	fixture, input := newLifecycleRecord(t, "complete the exact owner instruction\nsecond line\n")
	root := fixture.root
	action := newTestAction(ActionPromote, actor, input.EventID)
	action.Kind = TypeInstruction
	action.Assignee = assignee
	_, lifecycle, committed, err := Apply(root, action)
	if err != nil {
		t.Fatal(err)
	}
	action.MessageID = committed
	if lifecycle.State != StateOpen || lifecycle.CurrentID != committed || lifecycle.PromotedBy != actor {
		t.Fatalf("promotion = %#v", lifecycle)
	}
	wantAssignee := assignee
	if wantAssignee == "" {
		wantAssignee = actor
	}
	if lifecycle.Assignee != wantAssignee {
		t.Fatalf("assignee = %q, want %q", lifecycle.Assignee, wantAssignee)
	}
	record, projected, err := Project(root, "", input.EventID)
	if err != nil || record.Words != input.Words || !reflect.DeepEqual(projected, lifecycle) {
		t.Fatalf("projected = %#v, %#v, %v", record, projected, err)
	}
	return root, input, action, lifecycle
}

func newTestAction(operation, actor, instructionID string) Action {
	channel := ChannelAgentSession
	if actor == thread.HumanHandle {
		channel = ChannelOwnerTerminal
	}
	created := time.Date(2026, 12, 9, 20, 0, 0, 0, time.UTC)
	switch operation {
	case ActionResolve:
		created = created.Add(time.Minute)
	case ActionAccept:
		created = created.Add(90 * time.Second)
	case ActionSupersede:
		created = created.Add(2 * time.Minute)
	}
	// Apply derives an agent action's ID; only an owner action names its own.
	messageID := ""
	if actor == thread.HumanHandle {
		messageID = operation + "-" + instructionID
	}
	return Action{Schema: LifecycleSchema, Operation: operation, Actor: actor, Channel: channel,
		InstructionID: instructionID, MessageID: messageID, Created: created}
}

func writeActionHistory(t *testing.T, root *fsq.DeliveryRoot, action Action) {
	t.Helper()
	if action.MessageID == "" {
		action.MessageID = derivedID(t, action)
	}
	message, err := actionMessage(action)
	if err != nil {
		t.Fatal(err)
	}
	data, err := message.MarshalPreserveBody()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic(filepath.Join("agents", action.Actor, "outbox", "sent"), action.MessageID+".md", data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fsq.DeliverToInbox(root, thread.HumanHandle, action.MessageID+".md", data); err != nil {
		t.Fatal(err)
	}
}

func TestProjectOpenKeepsPromotedRecordAfterConflict(t *testing.T) {
	root, input, _, _ := promotedFixture(t, "lead", "coder")
	stale := newTestAction(ActionResolve, "coder", input.EventID)
	stale.MessageID = "stale-resolve"
	stale.ExpectedID = "stale"
	stale.State = StateDone
	writeActionHistory(t, root, stale)
	if _, _, err := Project(root, "", input.EventID); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicted history error = %v", err)
	}
	projections, err := ProjectOpen(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(projections) != 1 || projections[0].Record.MessageID != input.EventID || projections[0].ErrorCode != "conflict" ||
		projections[0].Lifecycle.PromotionID == "" || projections[0].Lifecycle.PromotedAt == "" ||
		projections[0].Lifecycle.Type != TypeInstruction || projections[0].Lifecycle.Assignee != "coder" {
		t.Fatalf("conflicted promoted projections = %#v", projections)
	}
}

func TestProjectOpenKeepsEarliestValidPromotionDuringRace(t *testing.T) {
	root, input, first, _ := promotedFixture(t, "lead", "coder")
	second := newTestAction(ActionPromote, "lead", input.EventID)
	second.MessageID = "promote-later"
	second.Created = first.Created.Add(time.Minute)
	second.Kind = TypeInstruction
	second.Assignee = "other"
	writeActionHistory(t, root, second)
	if _, _, err := Project(root, "", input.EventID); !errors.Is(err, ErrConflict) {
		t.Fatalf("racing promotions error = %v", err)
	}
	projections, err := ProjectOpen(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(projections) != 1 || projections[0].ErrorCode != "conflict" ||
		projections[0].Lifecycle.PromotionID != first.MessageID || projections[0].Lifecycle.Assignee != "coder" {
		t.Fatalf("racing promotion projections = %#v", projections)
	}
}

func TestProjectOpenWithoutEvidenceDoesNotWriteDerivedState(t *testing.T) {
	for _, tc := range []struct {
		name   string
		legacy bool
	}{{name: "empty"}, {name: "legacy only", legacy: true}} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newOwnerFixture(t, format.KindTodo, "legacy\n")
			if !tc.legacy {
				if err := os.Remove(filepath.Join(fixture.path, "agents", thread.HumanHandle, "outbox", "sent", testMessageID+".md")); err != nil {
					t.Fatal(err)
				}
			}
			projections, err := ProjectOpen(fixture.root)
			if err != nil || len(projections) != 0 {
				t.Fatalf("projections = %#v, %v", projections, err)
			}
			if _, err := os.Stat(filepath.Join(fixture.path, "extensions")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("evidence-free projection wrote cache state: %v", err)
			}
		})
	}
}

func settleLifecycleFile(t *testing.T, path string) {
	t.Helper()
	// Chtimes advances ctime now; backdating mtime settles the version immediately.
	past := time.Now().Add(-fsq.FileVersionSettle - 100*time.Millisecond)
	if err := os.Chtimes(path, past, past); err != nil {
		t.Fatal(err)
	}
}

func TestProjectOpenReparsesReplacedMessageID(t *testing.T) {
	for _, tc := range []struct {
		name      string
		sameSize  bool
		sameMTime bool
		inPlace   bool
	}{
		{name: "same size different mtime", sameSize: true},
		{name: "different size same mtime", sameMTime: true},
		{name: "same size and mtime", sameSize: true, sameMTime: true},
		{name: "same inode size and mtime", sameSize: true, sameMTime: true, inPlace: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture, input := newLifecycleRecord(t, "replace the cached legacy ID\n")
			root := fixture.root
			legacyID := "legacy-replaced"
			promote := newTestAction(ActionPromote, "lead", input.EventID)
			promote.MessageID = legacyID
			promote.Kind = TypeInstruction
			promote.Assignee = "coder"
			promotionMessage, err := actionMessage(promote)
			if err != nil {
				t.Fatal(err)
			}
			promotionData, err := promotionMessage.MarshalPreserveBody()
			if err != nil {
				t.Fatal(err)
			}
			legacy := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: legacyID,
				From: thread.HumanHandle, To: []string{"coder"}, Thread: "legacy", Kind: format.KindTodo,
				Created: "2026-01-02T00:00:00Z"}, Body: "legacy\n"}
			if tc.sameSize {
				legacy.Body = strings.Repeat("x", len(promotionData))
			}
			var data []byte
			for range 3 {
				data, err = legacy.Marshal()
				if err != nil {
					t.Fatal(err)
				}
				if !tc.sameSize {
					break
				}
				delta := len(promotionData) - len(data)
				if delta == 0 {
					break
				}
				if delta > 0 {
					legacy.Body += strings.Repeat("x", delta)
				} else {
					legacy.Body = legacy.Body[:len(legacy.Body)+delta]
				}
			}
			if tc.sameSize && len(data) != len(promotionData) {
				t.Fatalf("legacy size = %d, promotion size = %d", len(data), len(promotionData))
			}
			legacyPath := filepath.Join("agents", thread.HumanHandle, "inbox", "new", legacyID+".md")
			if _, err := root.WriteFileAtomic(filepath.Dir(legacyPath), filepath.Base(legacyPath), data, 0o600); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(filepath.Join(root.Base(), legacyPath))
			if err != nil {
				t.Fatal(err)
			}
			if tc.sameSize && tc.sameMTime {
				settleLifecycleFile(t, filepath.Join(root.Base(), legacyPath))
			}
			projections, err := ProjectOpen(root)
			if err != nil || len(projections) != 0 {
				t.Fatalf("initial projections = %#v, %v", projections, err)
			}
			if tc.inPlace {
				// Only the change time tells this rewrite apart: the inode,
				// size, mode and restored mtime all stay the same.
				if _, err := root.WriteFileAtomic(filepath.Join("agents", promote.Actor, "outbox", "sent"), legacyID+".md", promotionData, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root.Base(), legacyPath), promotionData, 0o600); err != nil {
					t.Fatal(err)
				}
				rewritten, err := os.Stat(filepath.Join(root.Base(), legacyPath))
				if err != nil || !os.SameFile(info, rewritten) {
					t.Fatalf("in-place rewrite changed the file identity: %v", err)
				}
			} else {
				if err := os.Remove(filepath.Join(root.Base(), legacyPath)); err != nil {
					t.Fatal(err)
				}
				writeActionHistory(t, root, promote)
			}
			if tc.sameMTime {
				path := filepath.Join(root.Base(), "agents", thread.HumanHandle, "inbox", "new", legacyID+".md")
				if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
					t.Fatal(err)
				}
			}
			if tc.sameSize && tc.sameMTime {
				settleLifecycleFile(t, filepath.Join(root.Base(), legacyPath))
			}
			projections, err = ProjectOpen(root)
			if err != nil || len(projections) != 1 || projections[0].Lifecycle.PromotionID != legacyID {
				t.Fatalf("replacement projections = %#v, %v", projections, err)
			}
		})
	}
}

func TestProjectOpenCachesOnlySettledHeaders(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no change time, so it never caches headers")
	}
	fixture, _ := newLifecycleRecord(t, "cache only settled headers\n")
	root := fixture.root
	legacy := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: "legacy-fresh",
		From: thread.HumanHandle, To: []string{"coder"}, Thread: "legacy", Kind: format.KindTodo,
		Created: "2026-01-02T00:00:00Z"}, Body: "legacy\n"}
	data, err := legacy.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(string(fsq.MailboxInboxNew), "legacy-fresh.md")
	// Settle the capture so that the cache has evidence to save.
	settleLifecycleFile(t, filepath.Join(fixture.path, "agents", thread.HumanHandle, "outbox", "sent", testMessageID+".md"))
	if _, err := root.WriteFileAtomic(filepath.Join("agents", thread.HumanHandle, "inbox", "new"), "legacy-fresh.md", data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ProjectOpen(root); err != nil {
		t.Fatal(err)
	}
	if _, cached := loadInstructionHeaderCache(root).Entries[key]; cached {
		t.Fatal("an unsettled header version was cached")
	}
	settleLifecycleFile(t, filepath.Join(root.Base(), "agents", thread.HumanHandle, "inbox", "new", "legacy-fresh.md"))
	if _, err := ProjectOpen(root); err != nil {
		t.Fatal(err)
	}
	if _, cached := loadInstructionHeaderCache(root).Entries[key]; !cached {
		t.Fatal("a settled header version was not cached")
	}
}

func checkProjectOpenDirectorySwap(t *testing.T, rounds int, reread bool) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no change time, so it never caches headers")
	}
	root, _, action, _ := promotedFixture(t, "lead", "coder")
	noiseCount, swapDelay := 1500, 15
	if reread {
		noiseCount, swapDelay = 50, 3
	}
	inbox := filepath.Join(root.Base(), "agents", thread.HumanHandle, "inbox", "new")
	other := inbox + ".other"
	name := action.MessageID + ".md"
	promotion := filepath.Join(inbox, name)
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	decoy := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: action.MessageID, From: thread.HumanHandle,
		To: []string{thread.HumanHandle}, Thread: "legacy", Kind: format.KindTodo, Created: "2026-01-02T00:00:00Z"}, Body: "decoy\n"}
	data, err := decoy.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
	// Noise in both directories keeps each scan long enough to race.
	for i := range noiseCount {
		noise := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: fmt.Sprintf("noise-%04d", i), From: "lead",
			To: []string{thread.HumanHandle}, Thread: "noise", Kind: format.KindStatus, Created: "2026-01-02T00:00:00Z"}, Body: "n\n"}
		data, err := noise.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(inbox, noise.Header.ID+".md")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(path, filepath.Join(other, noise.Header.ID+".md")); err != nil {
			t.Fatal(err)
		}
	}
	real, err := os.Lstat(promotion)
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(string(fsq.MailboxInboxNew), name)
	for round := range rounds {
		// A new change time makes the promotion a cache miss; it settles before the scan.
		if err := os.Chtimes(promotion, real.ModTime(), real.ModTime()); err != nil {
			t.Fatal(err)
		}
		settleLifecycleFile(t, promotion)
		// Unsettled noise is read on every scan; the promotion is settled.
		now := time.Now()
		for i := range noiseCount {
			if err := os.Chtimes(filepath.Join(inbox, fmt.Sprintf("noise-%04d.md", i)), now, now); err != nil {
				t.Fatal(err)
			}
		}
		done := make(chan error, 1)
		go func() {
			time.Sleep(time.Duration((round+1)*swapDelay) * time.Millisecond)
			done <- swapDirectories(inbox, other)
		}()
		_, _ = ProjectOpen(root)
		if err := <-done; errors.Is(err, errors.ErrUnsupported) {
			t.Skip("no atomic directory exchange on this platform")
		} else if err != nil {
			t.Fatal(err)
		}
		if current, err := os.Lstat(promotion); err != nil || !os.SameFile(current, real) {
			if err := swapDirectories(inbox, other); err != nil {
				t.Fatal(err)
			}
		}
		version, stable, err := fsq.LstatVersion(promotion, time.Now())
		if err != nil || !stable {
			t.Fatalf("promotion version = %v, %v", stable, err)
		}
		if entry, cached := loadInstructionHeaderCache(root).Entries[key]; cached && !entry.Lifecycle {
			if previous, complete := fsq.FileVersionFromFields(entry.File); complete && previous == version {
				t.Fatalf("round %d cached the other directory's header under the promotion's version", round)
			}
		}
		if reread {
			if projections, err := ProjectOpen(root); err != nil || len(projections) != 1 {
				t.Fatalf("restored directory projections = %#v, %v", projections, err)
			}
		}
	}
}

func TestProjectOpenCachesOnlyTheFileItRead(t *testing.T) {
	checkProjectOpenDirectorySwap(t, 6, false)
}

func TestProjectOpenRereadsReplacedMailboxDirectory(t *testing.T) {
	// One exchange must leave no derived row that can satisfy the restored
	// mailbox read. Removing only the directory-handle fix fails this assertion.
	checkProjectOpenDirectorySwap(t, 1, true)
}

func TestProjectOpenLookupErrorFails(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix file permissions prove lookup failures")
	}
	root, input, _, _ := promotedFixture(t, "lead", "coder")
	projections, err := ProjectOpen(root)
	if err != nil || len(projections) != 1 {
		t.Fatalf("first projection = %#v, %v", projections, err)
	}
	path := filepath.Join(root.Base(), "agents", thread.HumanHandle, "outbox", "sent", input.EventID+".md")
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(path, 0o600) }()
	if projections, err := ProjectOpen(root); err == nil {
		t.Fatalf("unreadable promoted capture returned %#v without an error", projections)
	}
}

// Released readers must understand a withdrawn resolution before its writer is enabled.
func TestLifecycleReadsWithdrawnResolution(t *testing.T) {
	action := newTestAction(ActionResolve, thread.HumanHandle, "capture-1")
	action.State = StateWithdrawn
	action.ExpectedID = "promote-1"
	message, err := actionMessage(action)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeAction(message, message.Header.Context[LifecycleContext])
	if err != nil || decoded.State != StateWithdrawn {
		t.Fatalf("decoded withdrawn resolution = %#v, %v", decoded, err)
	}
}

func TestLifecycleWithdrawnResolutionWrites(t *testing.T) {
	t.Run("current", func(t *testing.T) {
		root, input, _, promoted := promotedFixture(t, "lead", "coder")
		action := newTestAction(ActionResolve, thread.HumanHandle, input.EventID)
		action.State = StateWithdrawn
		action.ExpectedID = promoted.CurrentID
		if _, _, _, err := Apply(root, action); err != nil {
			t.Fatalf("withdrawn apply error = %v", err)
		}
		_, withdrawn, err := Project(root, "", input.EventID)
		if err != nil || withdrawn.State != StateWithdrawn || withdrawn.ResolutionID != action.MessageID || withdrawn.Actor != thread.HumanHandle {
			t.Fatalf("owner-written withdrawn history = %#v, %v", withdrawn, err)
		}
	})
	t.Run("back-dated refused", func(t *testing.T) {
		root, input, promotion, promoted := promotedFixture(t, "lead", "coder")
		action := newTestAction(ActionResolve, thread.HumanHandle, input.EventID)
		action.State = StateWithdrawn
		action.ExpectedID = promoted.CurrentID
		action.Created = promotion.Created.Add(-time.Second)
		if _, _, _, err := Apply(root, action); !errors.Is(err, ErrConflict) {
			t.Fatalf("back-dated withdrawn apply error = %v", err)
		}
		if _, err := root.Stat(filepath.Join("agents", thread.HumanHandle, "outbox", "sent", action.MessageID+".md")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("back-dated withdrawal was written: %v", err)
		}
		_, unchanged, err := Project(root, "", input.EventID)
		if err != nil || unchanged.State != StateOpen || unchanged.CurrentID != promoted.CurrentID {
			t.Fatalf("back-dated refusal changed lifecycle = %#v, %v", unchanged, err)
		}
	})
}

// Reader validation refuses an agent-written withdrawal even if a caller bypasses the CLI.
func TestLifecycleWithdrawnResolutionRequiresOwnerChannel(t *testing.T) {
	root, input, _, promoted := promotedFixture(t, "lead", "coder")
	action := newTestAction(ActionResolve, "coder", input.EventID)
	action.State = StateWithdrawn
	action.ExpectedID = promoted.CurrentID
	writeActionHistory(t, root, action)
	if _, _, err := Project(root, "", input.EventID); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("agent-written withdrawal error = %v", err)
	}
}

func TestLifecycleAssigneeAndOwnerResolve(t *testing.T) {
	t.Run("explicit assignee", func(t *testing.T) {
		root, input, _, current := promotedFixture(t, "lead", "coder")
		action := newTestAction(ActionResolve, "coder", input.EventID)
		action.ExpectedID, action.State = current.CurrentID, StateDone
		_, got, committed, err := Apply(root, action)
		if err != nil || got.State != StateDone || got.ResolutionID != committed {
			t.Fatalf("done = %#v, %v", got, err)
		}
		action.MessageID = committed
		stored, err := format.ReadMessageFileRoot(root, filepath.Join("agents", "coder", "outbox", "sent", action.MessageID+".md"))
		if err != nil || stored.Header.From != "coder" {
			t.Fatalf("agent action sender = %q, %v", stored.Header.From, err)
		}
		_, found, err := readLifecycleSenderOutbox(root, "coder", action.MessageID+".md")
		if err != nil || !found {
			t.Fatalf("agent sender outbox was not committed: found=%v, %v", found, err)
		}
	})
	t.Run("omitted assignee is promoter", func(t *testing.T) {
		root, input, _, current := promotedFixture(t, "lead", "")
		action := newTestAction(ActionResolve, "lead", input.EventID)
		action.ExpectedID, action.State = current.CurrentID, StateDone
		if _, got, _, err := Apply(root, action); err != nil || got.State != StateDone {
			t.Fatalf("promoter resolution = %#v, %v", got, err)
		}
	})
	t.Run("owner can resolve", func(t *testing.T) {
		root, input, _, current := promotedFixture(t, "lead", "coder")
		action := newTestAction(ActionResolve, thread.HumanHandle, input.EventID)
		action.ExpectedID, action.State = current.CurrentID, StateDone
		if _, got, _, err := Apply(root, action); err != nil || got.State != StateDone {
			t.Fatalf("owner resolution = %#v, %v", got, err)
		}
	})
	t.Run("another agent cannot resolve", func(t *testing.T) {
		root, input, _, current := promotedFixture(t, "lead", "coder")
		action := newTestAction(ActionResolve, "other", input.EventID)
		action.ExpectedID, action.State = current.CurrentID, StateDone
		if _, _, _, err := Apply(root, action); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("other agent error = %v", err)
		}
		_, got, err := Project(root, "", input.EventID)
		if err != nil || got.State != StateOpen {
			t.Fatalf("refusal changed lifecycle = %#v, %v", got, err)
		}
	})
}

func TestPromotionRequiresEvidenceAndCapturedLead(t *testing.T) {
	fixture, input := newLifecycleRecord(t, "owner evidence\n")
	root := fixture.root
	action := newTestAction(ActionPromote, "other", input.EventID)
	action.Kind = TypeInstruction
	if _, _, _, err := Apply(root, action); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("foreign lead promotion error = %v", err)
	}
	if _, err := root.Stat(filepath.Join("agents", "other", "outbox", "sent", action.MessageID+".md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused promotion was written: %v", err)
	}
	storedForeign := action
	storedForeign.MessageID = "stored-foreign-promotion"
	message, err := actionMessage(storedForeign)
	if err != nil {
		t.Fatal(err)
	}
	writeLifecycleMessage(t, root, message)
	if _, _, err := Project(root, "", input.EventID); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("stored foreign promotion error = %v", err)
	}

	tampered, tamperedInput := newLifecycleRecord(t, "tampered evidence\n")
	recordPath := filepath.Join("agents", thread.HumanHandle, "outbox", "sent", testMessageID+".md")
	encoded, err := tampered.root.ReadRegularNoFollow(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	tamperedData := bytes.Replace(encoded, []byte(Digest(tamperedInput.Words)), []byte(Digest("different words")), 1)
	if bytes.Equal(encoded, tamperedData) {
		t.Fatal("did not change the stored body digest")
	}
	if _, err := tampered.root.WriteFileAtomic(filepath.Dir(recordPath), filepath.Base(recordPath), tamperedData, 0o600); err != nil {
		t.Fatal(err)
	}
	unverifiedPromotion := newTestAction(ActionPromote, "lead", tamperedInput.EventID)
	unverifiedPromotion.Kind = TypeInstruction
	if _, _, _, err := Apply(tampered.root, unverifiedPromotion); !errors.Is(err, ErrConflict) {
		t.Fatalf("unverified promotion error = %v", err)
	}
	storedUnverified := unverifiedPromotion
	storedUnverified.MessageID = "stored-unverified-promotion"
	unverifiedMessage, err := actionMessage(storedUnverified)
	if err != nil {
		t.Fatal(err)
	}
	writeLifecycleMessage(t, tampered.root, unverifiedMessage)
	if _, _, err := Project(tampered.root, "", tamperedInput.EventID); !errors.Is(err, ErrConflict) {
		t.Fatalf("stored unverified promotion error = %v", err)
	}

	legacy := newOwnerFixture(t, format.KindTodo, "existing instruction\n")
	action = newTestAction(ActionPromote, thread.HumanHandle, testMessageID)
	action.Kind = TypeInstruction
	if _, _, _, err := Apply(legacy.root, action); !errors.Is(err, ErrConflict) {
		t.Fatalf("typed record promotion error = %v", err)
	}
}

func TestLegacyInstructionOwnerResolution(t *testing.T) {
	fixture := newOwnerFixture(t, format.KindTodo, "existing instruction\n")
	action := newTestAction(ActionResolve, thread.HumanHandle, testMessageID)
	action.ExpectedID, action.State = testMessageID, StateDone
	_, got, _, err := Apply(fixture.root, action)
	if err != nil || got.State != StateDone || got.CurrentID != action.MessageID {
		t.Fatalf("legacy resolution = %#v, %v", got, err)
	}
	message, err := format.ReadMessageFileRoot(fixture.root, filepath.Join("agents", thread.HumanHandle, "outbox", "sent", action.MessageID+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if len(message.Header.Refs) != 1 || message.Header.Refs[0] != testMessageID {
		t.Fatalf("legacy origin link duplicated refs: %v", message.Header.Refs)
	}
}

func TestStandingOrderWithdrawalRemainsTerminal(t *testing.T) {
	fixture, input := newLifecycleRecord(t, "keep this standing rule\n")
	root := fixture.root
	promotion := newTestAction(ActionPromote, "lead", input.EventID)
	promotion.Kind = TypeStandingOrder
	if _, _, _, err := Apply(root, promotion); err != nil {
		t.Fatal(err)
	}
	withdrawal := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: "standing-withdrawal",
		From: thread.HumanHandle, To: []string{thread.HumanHandle}, Thread: "standing-orders",
		Created: time.Date(2026, 12, 9, 20, 1, 0, 0, time.UTC).Format(time.RFC3339Nano), Kind: format.KindDecision,
		Labels: []string{"standing-order", "standing-order-withdrawn"}, Refs: []string{input.EventID}}, Body: "withdrawn\n"}
	writeLifecycleMessage(t, root, withdrawal)
	_, got, err := Project(root, "", input.EventID)
	if err != nil || got.State != StateWithdrawn || got.CurrentID != withdrawal.Header.ID {
		t.Fatalf("standing withdrawal = %#v, %v", got, err)
	}
}

func TestCRLFEvidencePromotesAndDeviationReasonStaysExact(t *testing.T) {
	fixture, input := newLifecycleRecord(t, "first line\r\nsecond line\r\n")
	promotion := newTestAction(ActionPromote, "lead", input.EventID)
	promotion.Kind = TypeInstruction
	_, current, _, err := Apply(fixture.root, promotion)
	if err != nil {
		t.Fatal(err)
	}
	resolution := newTestAction(ActionResolve, "lead", input.EventID)
	resolution.ExpectedID, resolution.State = current.CurrentID, StateDeviated
	resolution.Reason = "first reason\r\nsecond reason"
	_, got, _, err := Apply(fixture.root, resolution)
	if err != nil || got.Reason != resolution.Reason {
		t.Fatalf("CRLF resolution = %#v, %v", got, err)
	}
}

func TestLifecycleDeviationRequiresReason(t *testing.T) {
	root, input, _, current := promotedFixture(t, "lead", "coder")
	action := newTestAction(ActionResolve, "coder", input.EventID)
	action.ExpectedID, action.State = current.CurrentID, StateDeviated
	if _, _, _, err := Apply(root, action); !errors.Is(err, ErrInvalidAction) {
		t.Fatalf("missing reason error = %v", err)
	}
	action.Reason = "implemented a narrower verified path\n"
	_, got, _, err := Apply(root, action)
	if err != nil || got.State != StateDeviated || got.Reason != action.Reason {
		t.Fatalf("deviation = %#v, %v", got, err)
	}
}

func TestLifecycleReadsAccept(t *testing.T) {
	action := newTestAction(ActionAccept, thread.HumanHandle, "capture-1")
	action.ExpectedID = "deviation-1"
	message, err := actionMessage(action)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeAction(message, message.Header.Context[LifecycleContext])
	if err != nil || decoded.Operation != ActionAccept || decoded.ExpectedID != action.ExpectedID {
		t.Fatalf("decoded accept = %#v, %v", decoded, err)
	}
}

func TestLifecycleAcceptRejectsPromiseFields(t *testing.T) {
	for name, set := range map[string]func(*Action){
		"promise":    func(action *Action) { action.Promise = 1 },
		"due":        func(action *Action) { action.Due = "2026-12-16T18:00:00Z" },
		"trigger":    func(action *Action) { action.Trigger = "release done" },
		"escalation": func(action *Action) { action.EscalationID = "escalation-1" },
	} {
		t.Run(name, func(t *testing.T) {
			action := newTestAction(ActionAccept, thread.HumanHandle, "capture-1")
			action.ExpectedID = "deviation-1"
			set(&action)
			message, err := actionMessage(action)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := decodeAction(message, message.Header.Context[LifecycleContext]); !errors.Is(err, ErrInvalidAction) {
				t.Fatalf("accept with %s decoded: %v", name, err)
			}
		})
	}
}

func TestLifecycleAcceptDeviationOwnerOnlyAndExact(t *testing.T) {
	deviatedFixture := func(t *testing.T) (*fsq.DeliveryRoot, lifecycleInput, Action, Lifecycle) {
		root, input, _, current := promotedFixture(t, "lead", "coder")
		resolution := newTestAction(ActionResolve, "coder", input.EventID)
		resolution.ExpectedID, resolution.State = current.CurrentID, StateDeviated
		resolution.Reason = "implemented the verified subset\n"
		_, deviated, committed, err := Apply(root, resolution)
		if err != nil {
			t.Fatal(err)
		}
		resolution.MessageID = committed
		return root, input, resolution, deviated
	}
	t.Run("agent channel", func(t *testing.T) {
		root, input, _, deviated := deviatedFixture(t)
		agent := newTestAction(ActionAccept, "coder", input.EventID)
		agent.ExpectedID = deviated.CurrentID
		writeActionHistory(t, root, agent)
		if _, _, err := Project(root, "", input.EventID); !errors.Is(err, ErrUnauthorized) || !strings.Contains(err.Error(), "refusal=agent_channel") {
			t.Fatalf("agent acceptance error = %v", err)
		}
	})
	t.Run("stale", func(t *testing.T) {
		root, input, _, _ := deviatedFixture(t)
		stale := newTestAction(ActionAccept, thread.HumanHandle, input.EventID)
		stale.MessageID = "accept-stale-" + input.EventID
		stale.ExpectedID = "stale-current-id"
		writeActionHistory(t, root, stale)
		if _, _, err := Project(root, "", input.EventID); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "refusal=stale_expected_id") {
			t.Fatalf("stale acceptance error = %v", err)
		}
	})
	t.Run("back-dated refused", func(t *testing.T) {
		root, input, resolution, deviated := deviatedFixture(t)
		accept := newTestAction(ActionAccept, thread.HumanHandle, input.EventID)
		accept.ExpectedID = deviated.CurrentID
		accept.Created = resolution.Created.Add(-time.Second)
		if _, _, _, err := Apply(root, accept); !errors.Is(err, ErrConflict) {
			t.Fatalf("back-dated acceptance error = %v", err)
		}
		if _, err := root.Stat(filepath.Join("agents", thread.HumanHandle, "outbox", "sent", accept.MessageID+".md")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("back-dated acceptance was written: %v", err)
		}
		_, unchanged, err := Project(root, "", input.EventID)
		if err != nil || unchanged.State != StateDeviated || unchanged.AcceptedID != "" || unchanged.CurrentID != deviated.CurrentID {
			t.Fatalf("back-dated refusal changed lifecycle = %#v, %v", unchanged, err)
		}
	})
	t.Run("accepted and retained", func(t *testing.T) {
		root, input, resolution, deviated := deviatedFixture(t)
		accept := newTestAction(ActionAccept, thread.HumanHandle, input.EventID)
		accept.ExpectedID = deviated.CurrentID
		_, accepted, _, err := Apply(root, accept)
		if err != nil || accepted.State != StateDeviated || accepted.AcceptedID != accept.MessageID ||
			accepted.CurrentID != accept.MessageID || accepted.ResolutionID != resolution.MessageID || accepted.Reason != resolution.Reason || accepted.Actor != "coder" {
			t.Fatalf("accepted deviation = %#v, %v", accepted, err)
		}
		retained, err := ProjectRetained(root)
		if err != nil || len(retained) != 1 || retained[0].Lifecycle.AcceptedID != accept.MessageID || retained[0].Lifecycle.State != StateDeviated {
			t.Fatalf("retained accepted deviation = %#v, %v", retained, err)
		}
		repeat := newTestAction(ActionAccept, thread.HumanHandle, input.EventID)
		repeat.MessageID = "accept-repeat-" + input.EventID
		repeat.ExpectedID = deviated.CurrentID
		writeActionHistory(t, root, repeat)
		if _, _, err := Project(root, "", input.EventID); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "refusal=repeat_accept") ||
			!strings.Contains(err.Error(), "accepted_id="+accept.MessageID) {
			t.Fatalf("repeat acceptance error = %v", err)
		}
	})
	t.Run("not deviated", func(t *testing.T) {
		root, input, _, open := promotedFixture(t, "lead", "coder")
		notDeviated := newTestAction(ActionAccept, thread.HumanHandle, input.EventID)
		notDeviated.ExpectedID = open.CurrentID
		writeActionHistory(t, root, notDeviated)
		if _, _, err := Project(root, "", input.EventID); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "refusal=not_deviated") {
			t.Fatalf("open acceptance error = %v", err)
		}
	})
}

func TestLifecycleReplayAndDivergentResolutionFailClosed(t *testing.T) {
	root, input, _, current := promotedFixture(t, "lead", "coder")
	action := newTestAction(ActionResolve, "coder", input.EventID)
	action.ExpectedID, action.State = current.CurrentID, StateDone
	_, first, committed, err := Apply(root, action)
	if err != nil {
		t.Fatal(err)
	}
	action.MessageID = committed
	_, replay, _, err := Apply(root, action)
	if err != nil || !reflect.DeepEqual(replay, first) {
		t.Fatalf("replay = %#v, %v", replay, err)
	}
	messages, err := readOwnerMessages(root)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, stored := range messages {
		if stored.message.Header.ID == action.MessageID {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("replay wrote %d actions", count)
	}
	conflict := newTestAction(ActionResolve, "coder", input.EventID)
	conflict.ExpectedID, conflict.State = current.CurrentID, StateDeviated
	conflict.Reason = "another outcome\n"
	if _, _, _, err := Apply(root, conflict); !errors.Is(err, ErrConflict) {
		t.Fatalf("divergent writer error = %v", err)
	}
	conflict.MessageID = "divergent-" + action.MessageID
	message, err := actionMessage(conflict)
	if err != nil {
		t.Fatal(err)
	}
	writeLifecycleMessage(t, root, message)
	if _, _, err := Project(root, "", input.EventID); !errors.Is(err, ErrConflict) {
		t.Fatalf("divergent stored history error = %v", err)
	}
}

func TestLifecycleConcurrentResolutionsHaveOneWinner(t *testing.T) {
	root, input, _, current := promotedFixture(t, "lead", "coder")
	actions := []Action{newTestAction(ActionResolve, "coder", input.EventID), newTestAction(ActionResolve, "coder", input.EventID)}
	actions[0].State, actions[0].ExpectedID = StateDone, current.CurrentID
	actions[1].State, actions[1].ExpectedID = StateDeviated, current.CurrentID
	actions[1].Reason = "race outcome\n"
	start := make(chan struct{})
	errs := make([]error, len(actions))
	var wg sync.WaitGroup
	for i := range actions {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, _, _, errs[i] = Apply(root, actions[i])
		}()
	}
	close(start)
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("concurrent errors = %v, %v; want one winner", errs[0], errs[1])
	}
	_, got, err := Project(root, "", input.EventID)
	if err != nil || got.State != StateDone && got.State != StateDeviated {
		t.Fatalf("concurrent projection = %#v, %v", got, err)
	}
}

func TestLifecycleOwnerSupersessionRevalidatesCurrentInstruction(t *testing.T) {
	fixture, input := newLifecycleRecord(t, "old owner words\n")
	root := fixture.root
	promote := newTestAction(ActionPromote, "lead", input.EventID)
	promote.Kind = TypeInstruction
	_, current, _, err := Apply(root, promote)
	if err != nil {
		t.Fatal(err)
	}
	successorInput := addLifecycleRecord(t, fixture, "successor-capture", "replacement owner words\n", input.ObservedAt.Add(time.Second))
	successorPromote := newTestAction(ActionPromote, "lead", successorInput.EventID)
	successorPromote.Kind = TypeInstruction
	if _, _, _, err := Apply(root, successorPromote); err != nil {
		t.Fatal(err)
	}
	supersede := newTestAction(ActionSupersede, thread.HumanHandle, input.EventID)
	supersede.ExpectedID, supersede.SuccessorID = current.CurrentID, successorInput.EventID
	supersede.InstructionSHA256 = Digest("different words\n")
	if _, _, _, err := Apply(root, supersede); !errors.Is(err, ErrConflict) {
		t.Fatalf("wrong digest error = %v", err)
	}
	supersede.InstructionSHA256 = Digest(input.Words)
	stale := supersede
	stale.MessageID = "stale-supersession"
	stale.ExpectedID = "stale-current"
	if _, _, _, err := Apply(root, stale); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale expected ID error = %v", err)
	}
	if _, err := root.Stat(filepath.Join("agents", thread.HumanHandle, "outbox", "sent", stale.MessageID+".md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale supersession was written: %v", err)
	}
	staleMessage, err := actionMessage(stale)
	if err != nil {
		t.Fatal(err)
	}
	writeLifecycleMessage(t, root, staleMessage)
	if _, _, err := Project(root, "", input.EventID); !errors.Is(err, ErrConflict) {
		t.Fatalf("stored stale expected ID error = %v", err)
	}
	if err := root.Remove(filepath.Join("agents", thread.HumanHandle, "outbox", "sent", stale.MessageID+".md")); err != nil {
		t.Fatal(err)
	}
	missingSuccessor := supersede
	missingSuccessor.MessageID = "missing-successor"
	missingSuccessor.SuccessorID = "not-an-existing-record"
	if _, _, _, err := Apply(root, missingSuccessor); !errors.Is(err, ErrConflict) {
		t.Fatalf("missing successor error = %v", err)
	}
	agentAttempt := supersede
	agentAttempt.MessageID = ""
	agentAttempt.Actor, agentAttempt.Channel = "lead", ChannelAgentSession
	if _, _, _, err := Apply(root, agentAttempt); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("agent supersession error = %v", err)
	}
	_, got, _, err := Apply(root, supersede)
	if err != nil || got.State != StateSuperseded || got.SuccessorID != successorInput.EventID {
		t.Fatalf("supersession = %#v, %v", got, err)
	}

	// Retention sees both immutable evidence refs when part (b) consumes them.
	messages, err := readOwnerMessages(root)
	if err != nil {
		t.Fatal(err)
	}
	var refs []string
	for _, stored := range messages {
		if stored.message.Header.ID == supersede.MessageID {
			refs = stored.message.Header.Refs
		}
	}
	if !slices.Contains(refs, input.EventID) || !slices.Contains(refs, successorInput.EventID) {
		t.Fatalf("supersession did not protect both evidence IDs: %v", refs)
	}
	for _, id := range []string{input.EventID, successorInput.EventID} {
		if _, err := Lookup(root, "", id); err != nil {
			t.Fatalf("linked evidence %s was pruned: %v", id, err)
		}
	}
}

func TestSupersessionRejectsCyclesAndSupersededSuccessorsBeforeWriting(t *testing.T) {
	fixture, first := newLifecycleRecord(t, "first instruction\n")
	second := addLifecycleRecord(t, fixture, "second-capture", "second instruction\n", first.ObservedAt.Add(time.Second))
	third := addLifecycleRecord(t, fixture, "third-capture", "third instruction\n", first.ObservedAt.Add(2*time.Second))
	current := map[string]Lifecycle{}
	for _, input := range []lifecycleInput{first, second, third} {
		promotion := newTestAction(ActionPromote, "lead", input.EventID)
		promotion.Kind = TypeInstruction
		_, lifecycle, _, err := Apply(fixture.root, promotion)
		if err != nil {
			t.Fatal(err)
		}
		current[input.EventID] = lifecycle
	}
	link := newTestAction(ActionSupersede, thread.HumanHandle, first.EventID)
	link.ExpectedID, link.SuccessorID = current[first.EventID].CurrentID, second.EventID
	link.InstructionSHA256 = Digest(first.Words)
	if _, _, _, err := Apply(fixture.root, link); err != nil {
		t.Fatal(err)
	}
	bundle := testImportBundle(t)
	imported, err := newImportMessage(bundle.Source, bundle.Records[0], time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	writeImportTestMessage(t, importFixture{root: fixture.root}, imported)
	for _, attempt := range []struct {
		name, from, successor string
		want                  error
	}{
		{name: "cycle", from: second.EventID, successor: first.EventID, want: ErrConflict},
		{name: "already superseded successor", from: third.EventID, successor: first.EventID, want: ErrConflict},
		// Observed on main after #2703: a supersede linked native history to an imported record.
		{name: "imported successor", from: third.EventID, successor: imported.Header.ID, want: ErrUnsupportedProof},
	} {
		t.Run(attempt.name, func(t *testing.T) {
			action := newTestAction(ActionSupersede, thread.HumanHandle, attempt.from)
			action.MessageID += "-rejected"
			action.ExpectedID, action.SuccessorID = current[attempt.from].CurrentID, attempt.successor
			action.InstructionSHA256 = Digest(map[string]string{second.EventID: second.Words, third.EventID: third.Words}[attempt.from])
			if _, _, _, err := Apply(fixture.root, action); !errors.Is(err, attempt.want) {
				t.Fatalf("%s error = %v", attempt.name, err)
			}
			if _, err := fixture.root.Stat(filepath.Join("agents", thread.HumanHandle, "outbox", "sent", action.MessageID+".md")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s wrote a rejected action: %v", attempt.name, err)
			}
			if _, _, err := Project(fixture.root, "", attempt.from); err != nil {
				t.Fatalf("%s corrupted subsequent projection: %v", attempt.name, err)
			}
		})
	}
}

func TestUnrelatedLifecycleContextIsIgnored(t *testing.T) {
	root, input, _, _ := promotedFixture(t, "lead", "coder")
	stray := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: "unrelated-lifecycle",
		From: "other", To: []string{thread.HumanHandle}, Thread: CaptureThread,
		Created: time.Date(2026, 12, 9, 20, 3, 0, 0, time.UTC).Format(time.RFC3339Nano),
		Kind:    format.KindEvent, Context: map[string]any{LifecycleContext: map[string]any{}}}}
	writeLifecycleMessage(t, root, stray)
	_, got, err := Project(root, "", input.EventID)
	if err != nil || got.State != StateOpen {
		t.Fatalf("unrelated context changed projection = %#v, %v", got, err)
	}
}

func TestLifecycleRejectsActorAndEnvelopeMismatch(t *testing.T) {
	root, input, _, current := promotedFixture(t, "lead", "coder")
	owner := newTestAction(ActionResolve, "coder", input.EventID)
	owner.Channel = ChannelOwnerTerminal
	owner.ExpectedID, owner.State = current.CurrentID, StateDone
	if _, _, _, err := Apply(root, owner); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("non-owner owner-channel error = %v", err)
	}

	storedAction := newTestAction(ActionResolve, "coder", input.EventID)
	storedAction.ExpectedID, storedAction.State = current.CurrentID, StateDone
	storedAction.MessageID = derivedID(t, storedAction)
	stored, err := actionMessage(storedAction)
	if err != nil {
		t.Fatal(err)
	}
	stored.Header.From = "other"
	writeLifecycleMessage(t, root, stored)
	if _, _, err := Project(root, "", input.EventID); !errors.Is(err, ErrInvalidAction) {
		t.Fatalf("sender/actor mismatch error = %v", err)
	}
}

func TestProjectAllIgnoresPeerTodosInOwnerInbox(t *testing.T) {
	fixture, first := newLifecycleRecord(t, "first real record\n")
	legacy := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: "second-real-record",
		From: thread.HumanHandle, To: []string{thread.HumanHandle}, Thread: CaptureThread,
		Created: first.ObservedAt.Add(time.Second).Format(time.RFC3339Nano), Kind: format.KindDecision}, Body: "second real record\n"}
	writeLifecycleMessage(t, fixture.root, legacy)
	peer := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: "peer-request",
		From: "coder", To: []string{thread.HumanHandle}, Thread: "p2p/coder__user",
		Created: first.ObservedAt.Add(2 * time.Second).Format(time.RFC3339Nano), Kind: format.KindTodo}, Body: "peer work\n"}
	data, err := peer.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fsq.DeliverToInbox(fixture.root, thread.HumanHandle, peer.Header.ID+".md", data); err != nil {
		t.Fatal(err)
	}
	projections, err := projectAll(fixture.root)
	if err != nil || len(projections) != 2 {
		t.Fatalf("peer todo poisoned projectAll: %#v, %v", projections, err)
	}
	for _, projection := range projections {
		if projection.Record.MessageID == peer.Header.ID || projection.Err != nil {
			t.Fatalf("unexpected peer projection: %#v", projection)
		}
	}
}

func TestProjectAllKeepsConflictsOnTheirOwnRecord(t *testing.T) {
	fixture, first := newLifecycleRecord(t, "bad record\n")
	second := addLifecycleRecord(t, fixture, "good-record", "good record\n", first.ObservedAt.Add(time.Second))
	bad := newTestAction(ActionResolve, "lead", first.EventID)
	bad.ExpectedID, bad.State = "stale-current", StateDone
	bad.MessageID = derivedID(t, bad)
	message, err := actionMessage(bad)
	if err != nil {
		t.Fatal(err)
	}
	writeLifecycleMessage(t, fixture.root, message)
	projections, err := projectAll(fixture.root)
	if err != nil {
		t.Fatal(err)
	}
	if len(projections) != 2 {
		t.Fatalf("projectAll returned %d records", len(projections))
	}
	for _, projection := range projections {
		switch projection.Record.MessageID {
		case first.EventID:
			if projection.Err == nil {
				t.Fatal("bad record lost its conflict")
			}
		case second.EventID:
			if projection.Err != nil || projection.Lifecycle.State != StateUnpromoted {
				t.Fatalf("good record inherited conflict: %#v", projection)
			}
		default:
			t.Fatalf("unexpected projection: %#v", projection)
		}
	}
}

func TestProjectAllLookupConflictKeepsOriginalID(t *testing.T) {
	fixture, input := newLifecycleRecord(t, "known record\n")
	missing := newTestAction(ActionResolve, "lead", "missing-original")
	missing.ExpectedID, missing.State = "missing-current", StateDone
	missing.MessageID = derivedID(t, missing)
	message, err := actionMessage(missing)
	if err != nil {
		t.Fatal(err)
	}
	writeLifecycleMessage(t, fixture.root, message)
	projections, err := projectAll(fixture.root)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Projection{}
	for _, projection := range projections {
		byID[projection.Record.MessageID] = projection
	}
	failed := byID["missing-original"]
	if failed.Record.MessageID != "missing-original" || !errors.Is(failed.Err, ErrNotFound) || failed.ErrorCode != "not_found" {
		t.Fatalf("missing projection = %#v", failed)
	}
	if good := byID[input.EventID]; good.Err != nil || good.Lifecycle.State != StateUnpromoted {
		t.Fatalf("known record inherited missing error: %#v", good)
	}
}

func TestProjectAllUsesOriginalIDsAndReturnsResolverActor(t *testing.T) {
	fixture, first := newLifecycleRecord(t, "resolved instruction\n")
	promotion := newTestAction(ActionPromote, "lead", first.EventID)
	promotion.Kind, promotion.Assignee = TypeDecision, "coder"
	_, current, _, err := Apply(fixture.root, promotion)
	if err != nil {
		t.Fatal(err)
	}
	done := newTestAction(ActionResolve, "coder", first.EventID)
	done.ExpectedID, done.State = current.CurrentID, StateDone
	if _, _, _, err := Apply(fixture.root, done); err != nil {
		t.Fatal(err)
	}
	second := addLifecycleRecord(t, fixture, "unpromoted-capture", "unpromoted words\n", first.ObservedAt.Add(time.Second))
	legacy := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: "legacy-record",
		From: thread.HumanHandle, To: []string{thread.HumanHandle}, Thread: CaptureThread,
		Created: first.ObservedAt.Add(2 * time.Second).Format(time.RFC3339Nano), Kind: format.KindTodo}, Body: "legacy words\n"}
	writeLifecycleMessage(t, fixture.root, legacy)

	projections, err := projectAll(fixture.root)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Projection{}
	for _, projection := range projections {
		byID[projection.Record.MessageID] = projection
	}
	if len(projections) != 3 || byID[first.EventID].Lifecycle.Type != TypeDecision ||
		byID[first.EventID].Lifecycle.State != StateDone || byID[first.EventID].Lifecycle.Actor != "coder" ||
		byID[second.EventID].Lifecycle.State != StateUnpromoted || byID[legacy.Header.ID].Lifecycle.State != StateOpen {
		t.Fatalf("projectAll = %#v", projections)
	}
}

func TestLifecycleCopyOnlyInOwnerInboxIsIgnored(t *testing.T) {
	root, input, _, current := promotedFixture(t, "lead", "coder")
	done := newTestAction(ActionResolve, "coder", input.EventID)
	done.ExpectedID, done.State = current.CurrentID, StateDone
	done.MessageID = derivedID(t, done)
	message, err := actionMessage(done)
	if err != nil {
		t.Fatal(err)
	}
	data, err := message.MarshalPreserveBody()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fsq.DeliverToInbox(root, thread.HumanHandle, done.MessageID+".md", data); err != nil {
		t.Fatal(err)
	}
	_, lifecycle, err := Project(root, "", input.EventID)
	if err != nil || lifecycle.State != StateOpen {
		t.Fatalf("inbox-only copy resolved instruction = %#v, %v", lifecycle, err)
	}
	projections, err := projectAll(root)
	if err != nil || len(projections) != 1 || projections[0].Err != nil || projections[0].Lifecycle.State != StateOpen {
		t.Fatalf("inbox-only batch projection = %#v, %v", projections, err)
	}
}

func TestLifecycleIgnoresUnrelatedAgentOutboxes(t *testing.T) {
	root, input, _, _ := promotedFixture(t, "lead", "coder")
	if err := root.EnsureAgentDirsSynced("other"); err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic(filepath.Join("agents", "other", "outbox", "sent"), "broken-unrelated.md", []byte("not a message"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Project(root, "", input.EventID); err != nil {
		t.Fatalf("unrelated agent outbox was scanned: %v", err)
	}
}

func TestLifecycleSenderPathFailuresStayScopedToOneRecord(t *testing.T) {
	for _, tc := range []struct {
		name, from, symlinkTarget string
		wantError                 bool
	}{
		{name: "parent sender is ignored", from: "../meta"},
		{name: "escaping sender is ignored", from: "../../outside"},
		{name: "internal outbox symlink is local error", from: "other", symlinkTarget: "inside", wantError: true},
		{name: "external outbox symlink is local error", from: "other", symlinkTarget: "outside", wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture, first := newLifecycleRecord(t, "first record\n")
			second := addLifecycleRecord(t, fixture, "second-record", "second record\n", first.ObservedAt.Add(time.Second))
			promotion := newTestAction(ActionPromote, "lead", first.EventID)
			promotion.Kind = TypeInstruction
			promotion.MessageID = derivedID(t, promotion)
			message, err := actionMessage(promotion)
			if err != nil {
				t.Fatal(err)
			}
			message.Header.From = tc.from
			data, err := message.MarshalPreserveBody()
			if err != nil {
				t.Fatal(err)
			}
			if tc.symlinkTarget != "" {
				if err := fixture.root.EnsureAgentDirsSynced(tc.from); err != nil {
					t.Fatal(err)
				}
				target := filepath.Join(fixture.path, "linked-target")
				if tc.symlinkTarget == "outside" {
					target = t.TempDir()
				}
				if err := os.MkdirAll(target, 0o700); err != nil {
					t.Fatal(err)
				}
				sent := fsq.AgentOutboxSent(fixture.path, tc.from)
				if err := os.Remove(sent); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, sent); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			}
			if _, err := fsq.DeliverToInbox(fixture.root, thread.HumanHandle, message.Header.ID+".md", data); err != nil {
				t.Fatal(err)
			}
			_, _, err = Project(fixture.root, "", first.EventID)
			if (err != nil) != tc.wantError {
				t.Fatalf("Project error = %v, wantError=%v", err, tc.wantError)
			}
			projections, err := projectAll(fixture.root)
			if err != nil || len(projections) != 2 {
				t.Fatalf("projectAll = %#v, %v", projections, err)
			}
			for _, projection := range projections {
				switch projection.Record.MessageID {
				case first.EventID:
					if (projection.Err != nil) != tc.wantError || tc.wantError && projection.ErrorCode != "conflict" {
						t.Fatalf("target error = %v code %q", projection.Err, projection.ErrorCode)
					}
				case second.EventID:
					if projection.Err != nil {
						t.Fatalf("path error spread to unrelated record: %v", projection.Err)
					}
				}
			}
		})
	}
}

func TestRevalidationKeepsAnotherMessagesConflict(t *testing.T) {
	for _, order := range [][]string{{"valid", "conflicting"}, {"conflicting", "valid"}} {
		t.Run(order[0]+"-first", func(t *testing.T) {
			history := instructionHistory{byID: map[string]ownerMessage{}, messageErrors: map[string]error{}, recordIDs: map[string]bool{}, requiredIDs: map[string]bool{}}
			for _, id := range order {
				history.byID[id] = ownerMessage{message: format.Message{Header: format.Header{ID: id, Refs: []string{"instruction"}}}, senderOutbox: true}
			}
			history.messageErrors["conflicting"] = ErrConflict
			for i := 0; i < 200; i++ {
				revalidateLifecycleSenders(nil, &history)
				if !errors.Is(history.recordErrors["instruction"], ErrConflict) {
					t.Fatalf("conflict was cleared on iteration %d: %v", i, history.recordErrors)
				}
			}
		})
	}
}

func TestApplyRevalidatesSenderCopyLandingDuringScan(t *testing.T) {
	root, input, _, current := promotedFixture(t, "lead", "coder")
	done := newTestAction(ActionResolve, "coder", input.EventID)
	done.ExpectedID, done.State = current.CurrentID, StateDone
	done.MessageID = derivedID(t, done)
	message, err := actionMessage(done)
	if err != nil {
		t.Fatal(err)
	}
	data, err := message.MarshalPreserveBody()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fsq.DeliverToInbox(root, thread.HumanHandle, done.MessageID+".md", data); err != nil {
		t.Fatal(err)
	}

	locked := make(chan struct{})
	release := make(chan struct{})
	unlock := func() { close(release) }
	defer func() {
		select {
		case <-release:
		default:
			unlock()
		}
	}()
	lockDone := make(chan error, 1)
	go func() {
		lockDone <- WithOwnerEvidenceLock(root, func() error {
			close(locked)
			<-release
			return nil
		})
	}()
	select {
	case <-locked:
	case <-time.After(2 * time.Second):
		t.Fatal("evidence lock was not acquired")
	}
	owner := newTestAction(ActionSupersede, thread.HumanHandle, input.EventID)
	owner.Operation = ActionResolve
	owner.MessageID = "owner-conflicting-deviation"
	owner.ExpectedID, owner.State, owner.Reason = current.CurrentID, StateDeviated, "owner outcome\n"
	// Hold the missing sender result until the real outbox copy has landed.
	// Apply must revalidate it after acquiring the evidence lock.
	originalReader := lifecycleSenderOutboxReader
	scanned := make(chan struct{})
	finishScan := make(chan struct{})
	finish := func() { close(finishScan) }
	defer func() {
		select {
		case <-finishScan:
		default:
			finish()
		}
	}()
	lifecycleSenderOutboxReader = func(root *fsq.DeliveryRoot, handle, name string) (format.Message, bool, error) {
		if handle == "coder" && name == done.MessageID+".md" {
			close(scanned)
			<-finishScan
			return format.Message{}, false, nil
		}
		return originalReader(root, handle, name)
	}
	t.Cleanup(func() { lifecycleSenderOutboxReader = originalReader })
	ownerResult := make(chan error, 1)
	go func() {
		_, _, _, err := Apply(root, owner)
		ownerResult <- err
	}()
	select {
	case <-scanned:
	case <-time.After(2 * time.Second):
		t.Fatal("Apply did not scan the inbox-only sender copy")
	}
	lifecycleSenderOutboxReader = originalReader
	if err := root.EnsureAgentDirsSynced("coder"); err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic(filepath.Join("agents", "coder", "outbox", "sent"), done.MessageID+".md", data, 0o600); err != nil {
		t.Fatal(err)
	}
	finish()
	unlock()
	select {
	case err := <-ownerResult:
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("owner raced onto an already-done instruction: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("owner Apply did not finish")
	}
	if err := <-lockDone; err != nil {
		t.Fatal(err)
	}
	if _, err := root.Stat(filepath.Join("agents", thread.HumanHandle, "outbox", "sent", owner.MessageID+".md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("divergent owner action was written: %v", err)
	}
	record, lifecycle, err := Project(root, "", input.EventID)
	if err != nil || record.MessageID != input.EventID || lifecycle.State != StateDone || lifecycle.Actor != "coder" {
		t.Fatalf("raced projection = %#v, %#v, %v", record, lifecycle, err)
	}
}

func TestOutboxOnlyActionCountsOnceAfterIdenticalReplay(t *testing.T) {
	root, input, _, current := promotedFixture(t, "lead", "coder")
	done := newTestAction(ActionResolve, "coder", input.EventID)
	done.ExpectedID, done.State = current.CurrentID, StateDone
	done.MessageID = derivedID(t, done)
	message, err := actionMessage(done)
	if err != nil {
		t.Fatal(err)
	}
	data, err := message.MarshalPreserveBody()
	if err != nil {
		t.Fatal(err)
	}
	if err := root.EnsureAgentDirsSynced("coder"); err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic(filepath.Join("agents", "coder", "outbox", "sent"), done.MessageID+".md", data, 0o600); err != nil {
		t.Fatal(err)
	}
	_, before, err := Project(root, "", input.EventID)
	if err != nil || before.State != StateOpen {
		t.Fatalf("outbox-only action changed state = %#v, %v", before, err)
	}
	_, after, _, err := Apply(root, done)
	if err != nil || after.State != StateDone || after.ResolutionID != done.MessageID {
		t.Fatalf("replay = %#v, %v", after, err)
	}
	history, err := readOwnerMessages(root)
	if err != nil {
		t.Fatal(err)
	}
	copies := 0
	for _, stored := range history {
		if stored.message.Header.ID == done.MessageID {
			copies++
		}
	}
	if copies != 1 {
		t.Fatalf("replay projected %d copies", copies)
	}
}

func TestHistoryRefreshUnderLockReadsOnlyNewNames(t *testing.T) {
	fixture, _ := newLifecycleRecord(t, "base record\n")
	root := fixture.root
	const total = 8
	created := time.Date(2026, 12, 9, 20, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	for i := 0; i < total; i++ {
		id := fmt.Sprintf("existing-%04d", i)
		message := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: id,
			From: thread.HumanHandle, To: []string{thread.HumanHandle}, Thread: "routine",
			Created: created, Kind: format.KindStatus}, Body: "unrelated\n"}
		data, err := message.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(root.Base(), thread.HumanHandle), id+".md"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	history, err := scanInstructionHistory(root)
	if err != nil {
		t.Fatal(err)
	}
	// Any refresh that rereads an old name now fails on its invalid header.
	// Only the one new name can be read successfully.
	for i := 0; i < total; i++ {
		name := fmt.Sprintf("existing-%04d.md", i)
		if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(root.Base(), thread.HumanHandle), name), []byte("not a message\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	extra := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: "one-new-message",
		From: thread.HumanHandle, To: []string{thread.HumanHandle}, Thread: "routine",
		Created: created, Kind: format.KindStatus}, Body: "new\n"}
	data, err := extra.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic(filepath.Join("agents", thread.HumanHandle, "outbox", "sent"), extra.Header.ID+".md", data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WithOwnerEvidenceLock(root, func() error {
		return refreshInstructionHistory(root, &history)
	}); err != nil {
		t.Fatal(err)
	}
	newPath := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), extra.Header.ID+".md")
	if !history.files[newPath] {
		t.Fatalf("refresh did not read the new name %q", newPath)
	}
}

func TestUnknownLifecycleActionFailsClosed(t *testing.T) {
	root, input, _, _ := promotedFixture(t, "lead", "coder")
	unknown := newTestAction("future-action", "coder", input.EventID)
	unknown.MessageID = "future-action-" + input.EventID
	message, err := actionMessage(unknown)
	if err != nil {
		t.Fatal(err)
	}
	writeLifecycleMessage(t, root, message)
	if _, _, err := Project(root, "", input.EventID); !errors.Is(err, ErrInvalidAction) {
		t.Fatalf("unknown action error = %v", err)
	}
}

func TestLifecycleStatusAndReceiptAreNotResolution(t *testing.T) {
	root, input, _, current := promotedFixture(t, "lead", "coder")
	message := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: "ordinary-status",
		From: thread.HumanHandle, To: []string{thread.HumanHandle}, Thread: CaptureThread,
		Created: time.Date(2026, 12, 9, 20, 1, 0, 0, time.UTC).Format(time.RFC3339Nano),
		Kind:    format.KindStatus, Refs: []string{input.EventID, current.CurrentID}}, Body: "done\n"}
	data, err := message.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic(filepath.Join("agents", thread.HumanHandle, "outbox", "sent"), message.Header.ID+".md", data, 0o600); err != nil {
		t.Fatal(err)
	}
	_, got, err := Project(root, "", input.EventID)
	if err != nil || got.State != StateOpen {
		t.Fatalf("status became resolution = %#v, %v", got, err)
	}
}

func TestLifecycleWithdrawalDoesNotBecomeCompletion(t *testing.T) {
	root, input, _, _ := promotedFixture(t, "lead", "coder")
	withdrawal := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: "withdrawal",
		From: thread.HumanHandle, To: []string{thread.HumanHandle}, Thread: "standing-orders",
		Created: time.Date(2026, 12, 9, 20, 1, 0, 0, time.UTC).Format(time.RFC3339Nano), Kind: format.KindDecision,
		Labels: []string{"standing-order", "standing-order-withdrawn"}, Refs: []string{input.EventID}}, Body: "withdrawn\n"}
	writeLifecycleMessage(t, root, withdrawal)
	_, got, err := Project(root, "", input.EventID)
	if err == nil || !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "withdrawal") {
		t.Fatalf("ordinary instruction withdrawal error = %#v, %v", got, err)
	}
}

func writeLifecycleMessage(t *testing.T, root *fsq.DeliveryRoot, message format.Message) {
	t.Helper()
	data, err := message.MarshalPreserveBody()
	if err != nil {
		t.Fatal(err)
	}
	if err := root.EnsureAgentDirsSynced(message.Header.From); err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic(filepath.Join("agents", message.Header.From, "outbox", "sent"), message.Header.ID+".md", data, 0o600); err != nil {
		t.Fatal(err)
	}
	if message.Header.From != thread.HumanHandle && message.Header.Thread == CaptureThread {
		if _, err := fsq.DeliverToInbox(root, thread.HumanHandle, message.Header.ID+".md", data); err != nil {
			t.Fatal(err)
		}
	}
}
