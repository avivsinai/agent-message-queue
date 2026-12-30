package main

import (
	"bytes"

	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/notificationattempt"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/remote/closedroot"
	remotepi "github.com/avivsinai/agent-message-queue/internal/remote/pi"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/wakelock"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
)

func unsupported(name string) error {
	return fmt.Errorf("UNSUPPORTED_STATE: %q: keep this family on its host until supported", name)
}
func unsettled(name string) error {
	return fmt.Errorf("UNSETTLED_STATE: %q: settle pending work and stop its writer before pausing", name)
}
func unknown(rel string) error {
	return fmt.Errorf("UNSUPPORTED_STATE: %q: AMQ does not know this path; if another tool or a person made it, move it out of the queue folder and run the command again", rel)
}

// unsettledStep refuses a path and names the step that settles it. Only the
// path is quoted, so a command in the step works as printed.
type unsettledStep struct{ rel, step string }

func (e *unsettledStep) Error() string {
	return fmt.Sprintf("UNSETTLED_STATE: %q: %s", e.rel, e.step)
}

func wakePresent(rel, queue string) error {
	return &unsettledStep{rel, "the wake of this seat is running or did not end cleanly; close the seat; if its wake crashed, run amq doctor" + queue + " --fix-wake-locks"}
}

// queueOption names the queue that holds rel for a command of the user.
func queueOption(b *fsq.DeliveryRoot, rel, name string) string {
	return " --root " + hookfile.ShellQuote(filepath.Join(b.Base(), strings.TrimSuffix(rel, name)))
}

// localName removes the session directory from a path below the base root.
func localName(rel string) string {
	if top, rest, ok := strings.Cut(rel, "/"); ok && !fsq.BaseOwnsDirName(top) {
		return rest
	}
	return rel
}

// unknownExtension refuses extension state that no rule of the scan covers. It
// returns nil when AMQ owns the path and the caller has its own refusal.
func unknownExtension(rel string) error {
	name := localName(rel)
	layer, root := strings.CutPrefix(name, "extensions/")
	if p := strings.SplitN(name, "/", 4); !root && len(p) == 4 && p[0] == "agents" && p[2] == "extensions" {
		layer = p[3]
	} else if !root {
		return nil
	}
	layer, _, _ = strings.Cut(layer, "/")
	switch {
	case root:
		if slices.Contains([]string{"actiongate", "amq-team", "board", "chat-watch", "dispatch", "instructions", "permlearn", "teams", "thread-turn-cache"}, layer) {
			return nil
		}
	case slices.Contains([]string{"acp-host", "claude-adoption", "instructions", "pi-bridge"}, layer):
		return nil
	}
	return unknown(rel)
}

// remoteState names a directory that AMQ Remote owns. Its records stay on this
// host, so the walk ends there and inspectRemoteState checks them.
func remoteState(rel string) bool {
	p := strings.Split(localName(rel), "/")
	return len(p) == 2 && p[0] == "extensions" && p[1] == "remote" ||
		len(p) == 4 && p[0] == "agents" && p[2] == "extensions" && p[3] == "remote"
}

// inspectRemoteState reports whether AMQ Remote was used with any root of the
// family, and refuses while its state there owes something.
func inspectRemoteState(b *fsq.DeliveryRoot, roots []zapstate.Root) (bool, error) {
	used := false
	for _, r := range roots {
		dir, session := b, strings.TrimPrefix(r.Key, "session/")
		if r.Key == "base" {
			session = ""
		} else {
			var err error
			if dir, err = b.OpenDirectChild(session); err != nil {
				return false, err
			}
			defer func() { _ = dir.Close() }()
		}
		here, err := closedroot.InspectClosedRoot(dir)
		var refusal *closedroot.Refusal
		if errors.As(err, &refusal) {
			switch {
			case refusal.Unsupported:
				return false, fmt.Errorf("UNSUPPORTED_STATE: %q: %s", path.Join(session, refusal.Path), refusal.Reason)
			case refusal.Path == "":
				return false, fmt.Errorf("UNSETTLED_STATE: %s", refusal.Reason)
			}
			return false, &unsettledStep{path.Join(session, refusal.Path), refusal.Reason}
		}
		if err != nil {
			return false, err
		}
		used = used || here
	}
	return used, nil
}

// oldRemoteName refuses mail, or its receipt, whose name holds a ':'. Older
// versions of amq-remote named their answers so. It returns nil for any other
// path. dir is the open folder that holds rel.
func oldRemoteName(dir *fsq.DeliveryRoot, rel string) error {
	name := localName(rel)
	folder, file := path.Split(name)
	p := strings.Split(folder, "/")
	if !strings.Contains(file, ":") || len(p) < 4 || p[0] != "agents" {
		return nil
	}
	queue := " --root " + hookfile.ShellQuote(strings.TrimSuffix(dir.Base(), filepath.FromSlash("/"+path.Dir(name))))
	// A peer sees only the first 512 bytes, so the warning stands before the
	// command that deletes, and its root before --yes.
	step := "stop amq-remote; settle each open request of its thread, also to other seats: amq thread open --me " + p[1] + " --owed-to " + p[1] + " --max-age 0 --json" + queue +
		"; amq thread settle --me " + p[1] + " --older-than 0 --thread THREAD" + queue +
		"; wait a minute; this deletes the read history of all mailboxes there: amq cleanup" + queue + " --history-older-than 1m --yes"
	switch strings.Join(p[2:], "/") {
	case "inbox/new/":
		step = "read it with amq read --me " + p[1] + " --id " + hookfile.ShellQuote(strings.TrimSuffix(file, ".md")) + queue + "; run the command again"
	case "inbox/cur/", "receipts/":
	default:
		return nil
	}
	return &oldNameStep{&unsettledStep{rel, "an older amq-remote gave this name, which cannot move; the amq-zap README has each case; " + step}}
}

// oldNameStep is the refusal of oldRemoteName. Its cleanup can delete a request
// that AMQ Remote needs to complete an answer, so remoteOwes goes before it.
type oldNameStep struct{ *unsettledStep }

func (e *oldNameStep) Unwrap() error { return e.unsettledStep }

// remoteOwes refuses while AMQ Remote still owes something in the base root or
// in a session. An answer in one session can come from another one.
func remoteOwes(b *fsq.DeliveryRoot) error {
	items, err := b.ReadDir(".")
	if err != nil {
		return err
	}
	roots := []zapstate.Root{{Key: "base"}}
	for _, item := range items {
		if name := item.Name(); item.IsDir() && zapstate.Session(name) && !fsq.BaseOwnsDirName(name) {
			roots = append(roots, zapstate.Root{Key: "session/" + name})
		}
	}
	_, err = inspectRemoteState(b, roots)
	return err
}

// Walk only pinned directories. No archive path is passed to this walker.
func walkSlot(dir *fsq.DeliveryRoot, prefix string, visit func(string, bool) error) error {
	items, err := dir.ReadDir(".")
	if err != nil {
		return err
	}
	for _, item := range items {
		name := item.Name()
		rel := path.Join(prefix, name)
		if rel == "meta/zap" {
			info, err := dir.Lstat(name)
			if err != nil || !info.IsDir() || item.Type()&os.ModeSymlink != 0 {
				return unsupported(rel)
			}
			continue
		}
		if !zapstate.Safe(name) || name == ".git" || item.Type()&os.ModeSymlink != 0 {
			return cmp.Or(oldRemoteName(dir, rel), unsupported(rel))
		}
		info, err := dir.Lstat(name)
		if err != nil {
			return err
		}
		if info.Mode().Type() == os.ModeSocket && wakelock.IsControlSocketName(name) {
			// Without a lock beside it, no wake writes portable state here, so
			// the socket stays on this host (see withoutWakeLock).
			if p := strings.Split(localName(rel), "/"); len(p) == 3 && p[0] == "agents" {
				if !withoutWakeLock(dir, ".") {
					return wakePresent(rel, " --root "+hookfile.ShellQuote(filepath.Dir(filepath.Dir(dir.Base()))))
				}
				continue
			}
		}
		if !info.IsDir() && (!info.Mode().IsRegular() || !fsq.SingleLink(info)) {
			return cmp.Or(unknownExtension(rel), unsupported(rel))
		}
		if err := visit(rel, info.IsDir()); err != nil {
			return err
		}
		if info.IsDir() && !remoteState(rel) {
			child, err := dir.OpenDirectChild(name)
			if err != nil {
				return err
			}
			err = walkSlot(child, rel, visit)
			_ = child.Close()
			if err != nil {
				return err
			}
		}
	}
	return dir.VerifyBase()
}

func readRecord(b *fsq.DeliveryRoot, name string) ([]byte, error) {
	f, info, err := b.OpenRegularNoFollow(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if !fsq.SingleLink(info) || info.Size() > zapstate.MaxMetadata {
		return nil, unsupported(name)
	}
	data, err := io.ReadAll(io.LimitReader(f, zapstate.MaxMetadata+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != info.Size() {
		return nil, unsettled(name)
	}
	return data, nil
}

func archiveClassify(root zapstate.Root, name string, data []byte) (zapstate.Entry, error) {
	if name == "agents/"+thread.HumanHandle+"/outbox/sent/"+path.Base(name) {
		if original, ok := instruction.RetainedConflictOriginalName(path.Base(name)); ok {
			return zapstate.ClassifyRetainedConflict(root, name, data, original)
		}
	}
	return zapstate.Classify(root, name, data)
}

func familyManifest(b *fsq.DeliveryRoot, m zapgate.Marker, empty bool) (*zapstate.Manifest, error) {
	manifest := &zapstate.Manifest{Schema: zapstate.Schema, Env: m.Env, Incarnation: m.Incarnation}
	roots := map[string]*zapstate.Root{"base": {Key: "base", Namespace: b.Base()}}
	mail := map[string]map[string]bool{"base": {}}
	var records []zapstate.Entry
	err := walkSlot(b, "", func(rel string, dir bool) error {
		top, name, sub := strings.Cut(rel, "/")
		key := "base"
		if !fsq.BaseOwnsDirName(top) {
			if !zapstate.Session(top) || !sub && !dir {
				return unknown(filepath.Join(b.Base(), rel))
			}
			key = "session/" + top
			if !sub {
				info, err := b.Lstat(rel + "/agents")
				if err != nil || !info.IsDir() {
					return unknown(filepath.Join(b.Base(), rel))
				}
				roots[key] = &zapstate.Root{Key: key, Namespace: filepath.Join(b.Base(), top)}
				mail[key] = map[string]bool{}
				return nil
			}
		} else {
			name = rel
		}
		root := roots[key]
		if root == nil {
			return unsupported(rel)
		}
		if dir {
			if strings.HasPrefix(name, "agents/") && strings.Contains(name, "/extensions/pi-bridge/") {
				// The bridge directory's owner check accepted these local records.
				return nil
			}
			if err := queueDir(rel, name, mail[key]); err != nil {
				return err
			}
			if name == "meta/launch" {
				if key != "base" {
					session, err := b.OpenDirectChild(top)
					if err != nil {
						return err
					}
					defer func() { _ = session.Close() }()
					if err := launch.InspectClosedResidue(session); err != nil {
						return &unsettledStep{rel, "start the seat again, then run amq launch close --root " + hookfile.ShellQuote(root.Namespace) + "; " + err.Error()}
					}
					return nil
				}
				if err := launch.InspectClosedResidue(b); err != nil {
					return &unsettledStep{rel, "run amq launch close --root " + hookfile.ShellQuote(root.Namespace) + "; " + err.Error()}
				}
				return nil
			}
			p := strings.Split(name, "/")
			if len(p) == 4 && p[0] == "agents" && p[2] == "extensions" && p[3] == "pi-bridge" {
				session := b
				if key != "base" {
					var err error
					session, err = b.OpenDirectChild(top)
					if err != nil {
						return err
					}
					defer func() { _ = session.Close() }()
				}
				if err := remotepi.InspectClosedResidue(session, p[1]); err != nil {
					remedy := "start the seat again, wait for its Pi bridge to settle, then run amq launch close --root " + hookfile.ShellQuote(root.Namespace)
					return &unsettledStep{rel, remedy + "; " + err.Error()}
				}
				return nil
			}
			return nil
		}
		if strings.HasPrefix(name, "meta/launch/") {
			// The directory-level owner check validated these closed records;
			// none of them travels with the queue.
			return nil
		}
		if strings.HasPrefix(name, "bridge/") {
			dir := b
			if key != "base" {
				var err error
				dir, err = b.OpenDirectChild(top)
				if err != nil {
					return err
				}
				defer func() { _ = dir.Close() }()
			}
			return bridgeRecord(dir, root, name)
		}
		local, err := localRecord(b, rel, name)
		if err != nil || local {
			return err
		}
		data, err := readRecord(b, rel)
		if err != nil {
			return err
		}
		e, err := archiveClassify(*root, name, data)
		if err != nil {
			return err
		}
		if e.Class != "roster" && e.Class != "display_alias" {
			mail[key][strings.Split(name, "/")[1]] = true
		}
		if empty {
			if e.Class != "roster" {
				return fmt.Errorf("UNSETTLED_STATE: %q: choose an empty destination", rel)
			}
			cfg, err := zapstate.Roster(data)
			if err != nil || len(cfg.Agents) != 0 {
				return unsettled(rel)
			}
		}
		records = append(records, e)
		return nil
	})
	if old := (*oldNameStep)(nil); errors.As(err, &old) {
		err = cmp.Or(remoteOwes(b), err)
	}
	if err != nil {
		return nil, err
	}
	for key, r := range roots {
		for handle, keep := range mail[key] {
			if keep {
				r.Mailboxes = append(r.Mailboxes, handle)
			}
		}
		slices.Sort(r.Mailboxes)
		manifest.Roots = append(manifest.Roots, *r)
	}
	slices.SortFunc(manifest.Roots, func(a, b zapstate.Root) int { return cmp.Compare(a.Key, b.Key) })
	if _, err := inspectRemoteState(b, manifest.Roots); err != nil {
		return nil, err
	}
	for i := range records {
		if o := records[i].Origin; o != nil {
			o.Host = roots[records[i].Root].Host
			if o.Host == "" {
				o.Host = roots["base"].Host
			}
		}
	}
	for i := range manifest.Roots {
		if manifest.Roots[i].Host == "" {
			manifest.Roots[i].Host = roots["base"].Host
		}
	}
	slices.SortFunc(records, func(a, b zapstate.Entry) int { return cmp.Or(cmp.Compare(a.Root, b.Root), cmp.Compare(a.Path, b.Path)) })
	manifest.Entries = records
	return manifest, nil
}

func queueDir(rel, name string, mail map[string]bool) error {
	switch name {
	case "agents", "threads", "meta", "meta/zap", "meta/launch", "meta/removing", "bridge", "bridge/exchange", "bridge/pairing", "bridge/peers", "bridge/trusted", "bridge/ledger", "bridge/ledger/v3", "bridge/tx", "bridge/rx", "bridge/outbox", "bridge/drop", "bridge/receipts", "extensions", "extensions/dispatch", "extensions/dispatch/pull", "extensions/thread-turn-cache", "extensions/board", "extensions/chat-watch", "extensions/amq-team", "extensions/remote", "extensions/instructions":
		return nil
	}
	p := strings.Split(name, "/")
	if len(p) == 4 && strings.HasPrefix(name, "bridge/ledger/v3/") && len(p[3]) == 2 && strings.Trim(p[3], "abcdefghijklmnopqrstuvwxyz234567") == "" {
		return nil
	}
	if len(p) == 3 && p[0] == "bridge" && (p[1] == "tx" || p[1] == "rx") {
		if _, err := xferv3.ParseHost(p[2]); err == nil {
			return nil
		}
	}
	if len(p) == 3 && strings.HasPrefix(name, "extensions/thread-turn-cache/") && fsq.ValidateHandle(p[2]) == nil {
		return nil
	}
	if name == "meta/launch/conversations" || name == "meta/launch/executions" || name == "meta/launch/handles" || name == "meta/launch/evidence" || name == "meta/launch/evidence/by-handle" || len(p) == 5 && p[0] == "meta" && p[1] == "launch" && p[2] == "evidence" && p[3] == "by-handle" && fsq.ValidateHandle(p[4]) == nil {
		return nil
	}
	if len(p) < 2 || p[0] != "agents" || fsq.ValidateHandle(p[1]) != nil {
		return cmp.Or(unknownExtension(rel), unsupported(rel))
	}
	if len(p) == 2 {
		return nil
	}
	switch fsq.MailboxLeaf(strings.Join(p[2:], "/")) {
	case "inbox", "outbox", "dlq", fsq.MailboxInboxTmp, fsq.MailboxInboxNew, fsq.MailboxInboxCur, fsq.MailboxOutboxSent, fsq.MailboxDLQNew, fsq.MailboxDLQCur, fsq.MailboxDLQTmp, "acks", fsq.MailboxAckReceived, fsq.MailboxAckSent:
		mail[p[1]] = true
	case fsq.MailboxFollowUps, fsq.MailboxReceipts, fsq.MailboxReceiptsPending, fsq.MailboxDLQLocks, "remote-files", wakelock.DialogFileName, "extensions", "extensions/acp-host", "extensions/pi-bridge", "extensions/instructions", "extensions/remote":
	default:
		if len(p) == 3 && strings.HasPrefix(p[2], dialogDirTemp) && hostStateTemp(p[2]) {
			return nil // The directory of dialogs that a killed writer did not install.
		}
		if len(p) == 3 && !strings.HasPrefix(p[2], ".wake") {
			return unknown(rel)
		}
		return cmp.Or(unknownExtension(rel), unsupported(rel))
	}
	return nil
}

func localRecord(b *fsq.DeliveryRoot, rel, name string) (bool, error) {
	// The directory-level launch inspector owns the complete closed set,
	// including empty session-creation locks. No generic launch file bypasses it.
	switch name {
	case displayid.SidecarPath:
		if rel != name {
			return true, unsupported(rel)
		}
		return false, nil
	case displayid.SidecarLockPath:
		if rel != name {
			return true, unsupported(rel)
		}
		return true, nil
	case "meta/config.json":
		return false, nil
	case "meta/zap-binding":
		if rel != name {
			return true, unsupported(rel)
		}
		return true, nil
	case "meta/reply.lock", "meta/zap-register.lock", "meta/zap-writers.lock", "meta/config.lock", "meta/removing.lock", "meta/launch/lease.lock", "meta/launch/lease.json", "meta/launch/native-adoption.lock", "extensions/board/writer.lock", "extensions/board/commit.lock", "extensions/board/evidence.lock":
		return true, nil
	case "extensions/instructions/instruction-headers.json":
		// Derived cache; rebuilt from outbox/sent on first read.
		return true, nil
	}
	p := strings.Split(name, "/")
	if len(p) == 4 && strings.HasPrefix(name, "extensions/dispatch/pull/") && strings.HasSuffix(p[3], ".lock") && fsq.ValidateHandle(strings.TrimSuffix(p[3], ".lock")) == nil {
		return true, nil
	}
	if key, ok := strings.CutSuffix(name, ".lock"); ok && len(p) == 3 && strings.HasPrefix(name, "extensions/dispatch/") {
		// Each item leaves its lock behind under the hash of the item name.
		if hash := path.Base(key); len(hash) == 64 && strings.Trim(hash, "0123456789abcdef") == "" {
			return true, freeLock(b, rel, "an amq dispatch command still runs; wait until it ends")
		}
	}
	if len(p) == 4 && p[0] == "extensions" && p[1] == "thread-turn-cache" && (p[3] == "v1.json" || p[3] == "standing-orders-v2.json") {
		data, err := readRecord(b, rel)
		if err != nil || !json.Valid(data) {
			return true, unsupported(rel)
		}
		return true, nil
	}
	if len(p) < 3 || p[0] != "agents" {
		if err := unknownExtension(rel); err != nil {
			return true, err
		}
		if len(p) == 1 {
			return true, unknown(filepath.Join(b.Base(), rel))
		}
		if strings.HasPrefix(name, "meta/config.json") {
			return true, unknown(rel) // A backup that an editor or a person made.
		}
		if strings.HasPrefix(name, "meta/launch/") || strings.HasPrefix(name, "meta/removing/") || strings.HasPrefix(name, "bridge/") || strings.HasPrefix(name, "extensions/dispatch/") {
			return true, unsettled(rel)
		}
		return true, unsupported(rel)
	}
	leaf := strings.Join(p[2:], "/")
	switch leaf {
	case ".handoff.lock":
		return true, nil
	case ".rewake-hook.lock":
		return true, freeLock(b, rel, "a writer still holds this lock; stop it before pausing")
	case ".rewake-hook.owner":
		data, err := readRecord(b, rel)
		if err != nil {
			return true, err
		}
		// The waiter stores its "<pid>-<unix nanoseconds>" name as a JSON string.
		var owner string
		if err := json.Unmarshal(data, &owner); err != nil {
			return true, unsupported(rel)
		}
		pid, stamp, _ := strings.Cut(owner, "-")
		for _, field := range []string{pid, stamp} {
			if n, err := strconv.ParseUint(field, 10, 63); err != nil || n == 0 {
				return true, unsupported(rel)
			}
		}
		return true, nil
	case ".rewake-hook-state.json":
		data, err := readRecord(b, rel)
		if err != nil {
			return true, err
		}
		var record struct {
			Schema        int      `json:"schema"`
			ClaudeSession string   `json:"claude_session"`
			RangIDs       []string `json:"rang_ids"`
		}
		if err := json.Unmarshal(data, &record); err != nil || record.Schema != 1 {
			return true, unsupported(rel)
		}
		return true, nil
	case ".held-hook.json":
		// Its entries name inbox files by inode, so they mean nothing on another
		// host. The mail moves; an unsettled entry costs at most one more doorbell.
		data, err := readRecord(b, rel)
		if err != nil {
			return true, err
		}
		var record struct {
			Schema    int                        `json:"schema"`
			Offer     map[string]json.RawMessage `json:"offer"`
			Submitted map[string]json.RawMessage `json:"possibly_submitted"`
		}
		if json.Unmarshal(data, &record) != nil || record.Schema != 1 {
			return true, unsupported(rel)
		}
		return true, nil
	case ".wake.compact.json":
		// Compaction evidence of one harness session on this host.
		data, err := readRecord(b, rel)
		if err != nil {
			return true, err
		}
		var record struct {
			Schema  int    `json:"schema"`
			Session string `json:"session_id"`
			Source  string `json:"source"`
		}
		if json.Unmarshal(data, &record) != nil || record.Schema != 1 || record.Source != "pre-compact" && record.Source != "compact" {
			return true, unsupported(rel)
		}
		return true, nil
	case ".wake.submit":
		// It names a process and a terminal of this host.
		data, err := readRecord(b, rel)
		if err != nil {
			return true, err
		}
		if _, err := wakelock.DecodeSubmit(data); err != nil {
			return true, unsupported(rel)
		}
		return true, nil
	case ".wake.selfupgrade.attempt":
		return true, inspectSelfUpgradeResidue(b, rel)
	case ".wake.selfupgrade":
		data, err := readRecord(b, rel)
		if err != nil || !json.Valid(data) {
			return true, unsupported(rel)
		}
		return true, nil
	case ".wake.lock":
		return true, wakePresent(rel, queueOption(b, rel, name))
	case ".wake.prepared", ".wake.repair-floor":
		// This file without a lock does not prove that its wake ended. A new
		// wake removes the lock of a wake that it cannot verify and does not
		// stop it; that wake can run on until its next doorbell.
		return true, &unsettledStep{rel, "a wake of this seat did not end cleanly and left no lock that proves its end; if the project moved away from this computer, no seat can open here, so restart the computer and move this file out of the queue folder; if not, open the seat again, exit it, then run amq doctor" + queueOption(b, rel, name) + " --fix-wake-locks"}
	case ".rules-change.lock", ".wake.lifecycle.lock", ".wake.dialog.lock", ".wake.log", ".wake.repair.log", ".presence.lock", "follow-ups/.lock", "receipts/" + fsq.NotificationJournal + ".lock":
		return true, nil
	case fsq.OwnerEvidenceCaptureLock, fsq.OwnerEvidenceCleanupLock, fsq.StandingOrderNoticeDeliveryLock:
		if p[1] != "user" {
			return true, unsupported(rel)
		}
		return true, nil
	case fsq.OwnerEvidenceGenerationFile:
		if p[1] != "user" {
			return true, unsupported(rel)
		}
		data, err := readRecord(b, rel)
		if err != nil {
			return true, err
		}
		fields := strings.Fields(string(data))
		if len(fields) < 1 || len(fields) > 2 {
			return true, unsupported(rel)
		}
		for _, f := range fields {
			if _, err := strconv.ParseUint(f, 10, 64); err != nil {
				return true, unsupported(rel)
			}
		}
		return true, nil
	case "receipts/" + fsq.NotificationJournal, "receipts/" + fsq.NotificationJournal + ".1":
		data, err := readRecord(b, rel)
		if err != nil {
			return true, err
		}
		for line := range bytes.Lines(data) {
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			var record notificationattempt.Record
			if json.Unmarshal(line, &record) != nil || notificationattempt.ValidateRecord(record, p[1]) != nil {
				return true, unsupported(rel)
			}
		}
		return true, nil
	case ".rules-change.json", ".wake.settings", ".wake.settings.applied", wakelock.TargetFileName, ".wake.state", "presence.json", "identity.json", ".stop-hook-state.json", ".stop-owed-state.json", ".wake-owner-marks.json":
		// The injector target and the state that repeats it say how to ring a
		// seat of this host, not that a wake runs. A wake keeps both when it ends.
		data, err := readRecord(b, rel)
		if err != nil {
			return true, err
		}
		if !json.Valid(data) {
			return true, unsupported(rel)
		}
		if leaf == "presence.json" {
			var row presence.Presence
			if json.Unmarshal(data, &row) != nil || row.Handle != p[1] {
				return true, unsupported(rel)
			}
		}
		if leaf == "identity.json" {
			if _, err := agentidentity.Parse(data, p[1]); err != nil {
				return true, unsupported(rel)
			}
		}
		return true, nil
	}
	if hostStateTemp(leaf) {
		return true, nil
	}
	for _, source := range []string{wakelock.RestartFileName, wakelock.TargetFileName} {
		if _, ok := wakelock.ParseQuarantineName(source, leaf); ok {
			// Evidence of a wake file of this host that a later wake set aside.
			return true, nil
		}
	}
	if _, ok := wakelock.ParseQuarantineName(wakelock.FileName, leaf); ok {
		return true, &unsettledStep{rel, "a damaged wake lock was set aside, which does not prove that its wake ended; make sure that no amq wake process runs for this seat, then run amq cleanup --wake-quarantine-older-than 1s" + queueOption(b, rel, name)}
	}
	if entry, ok := strings.CutPrefix(leaf, wakelock.DialogFileName+"/"); leaf == wakelock.DialogFileName || ok && (entry == wakelock.DialogSingleEntry || wakelock.IsDialogEntryName(entry)) {
		// A dialog of one harness process on this host.
		data, err := readRecord(b, rel)
		if err != nil {
			return true, err
		}
		if wakelock.ValidDialogRecord(data) {
			return true, nil
		}
	}
	if leaf == wakelock.DialogFileName || strings.HasPrefix(leaf, wakelock.DialogFileName+"/") {
		return true, &unsettledStep{rel, "no AMQ release writes this form of a dialog record; close the seat, then run amq wake dialog --me " + p[1] + queueOption(b, rel, name) + " close < /dev/null"}
	}
	if len(p) == 5 && p[2] == "dlq" && p[3] == "locks" && strings.HasSuffix(p[4], ".md.lock") && fsq.ValidateMessageFilename(strings.TrimSuffix(p[4], ".lock")) == nil {
		return true, nil
	}
	// agents/<seat>/extensions/instructions/capture.json: host-local binding.
	// Skip it — prompt capture settings stay on this host; run the setup on
	// the destination again. Decode to catch corruption.
	if leaf == "extensions/instructions/capture.json" {
		data, err := readRecord(b, rel)
		if err != nil {
			return true, err
		}
		if !json.Valid(data) {
			return true, unsupported(rel)
		}
		if _, err := instruction.DecodeCaptureConfig(data); err != nil {
			return true, unsupported(rel)
		}
		return true, nil
	}
	// agents/user/outbox/sent/.amq-capture-*.md: staged capture, not yet
	// ingested. The next owner send or handoff under the owner-evidence lock
	// ingests it (ingestStagedCaptures).
	if p[1] == "user" && strings.HasPrefix(leaf, "outbox/sent/.amq-capture-") && strings.HasSuffix(leaf, ".md") {
		return true, &unsettledStep{rel, "staged capture; to ingest it, run amq send" + queueOption(b, rel, name) + " --me user --to user --allow-self --kind status --notify passive --body 'Ingest staged owner captures before the transfer.'"}
	}
	if strings.HasPrefix(leaf, "extensions/pi-bridge/") {
		return true, nil
	}
	if err := unknownExtension(rel); err != nil {
		return true, err
	}
	if strings.HasPrefix(leaf, ".wake.") || strings.HasPrefix(leaf, "receipts-pending/") || strings.HasPrefix(leaf, string(fsq.MailboxInboxTmp)+"/") || strings.HasPrefix(leaf, string(fsq.MailboxDLQTmp)+"/") || strings.HasPrefix(leaf, "extensions/") {
		return true, unsettled(rel)
	}
	if len(p) == 3 {
		return true, unknown(rel) // No portable record lives directly in a seat folder.
	}
	return false, nil
}

// freeLock accepts an empty lock file that no process holds.
func freeLock(b *fsq.DeliveryRoot, rel, held string) error {
	file, info, err := b.OpenRegularNoFollow(rel)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	if info.Size() != 0 {
		return unsupported(rel)
	}
	if free, err := lock.TryLock(file); err != nil || !free {
		return &unsettledStep{rel, held}
	}
	_ = lock.Unlock(file)
	return nil
}

// withoutWakeLock reports that a seat directory holds no wake lock. A wake that
// a later wake superseded can run without the lock, but it writes no portable
// state and ends at its next doorbell.
func withoutWakeLock(b *fsq.DeliveryRoot, dir string) bool {
	_, err := b.Lstat(path.Join(dir, wakelock.FileName))
	return errors.Is(err, os.ErrNotExist)
}

// dialogDirTemp starts the name of a directory of dialogs before its install.
const dialogDirTemp = wakelock.DialogFileName + ".dir.tmp."

// piDialogNonce is the UUID that the Pi bridge appends to its dialog temp file.
var piDialogNonce = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// hostStateTemp reports an unpublished copy of a host-local seat file, which a
// writer killed before its rename leaves behind. No reader opens it, so its
// bytes can be partial. Only the exact name form of each file's writer counts.
func hostStateTemp(leaf string) bool {
	digits := func(s string) bool { return s != "" && strings.Trim(s, "0123456789") == "" }
	if dir, entry, ok := strings.Cut(leaf, "/"); ok && strings.HasPrefix(dir, dialogDirTemp) {
		return hostStateTemp(dir) && (entry == wakelock.DialogSingleEntry || wakelock.IsDialogEntryName(entry) || hostStateTemp(wakelock.DialogFileName+"/"+entry))
	}
	// The co-op hooks let os.CreateTemp append digits.
	for _, name := range []string{".rewake-hook.owner", ".rewake-hook-state.json", ".stop-hook-state.json", ".stop-owed-state.json", ".wake.compact.json"} {
		if suffix, ok := strings.CutPrefix(leaf, name+".tmp."); ok {
			return digits(suffix)
		}
	}
	// The wake appends its process id and a 12-byte nonce.
	for _, name := range []string{".held-hook.json", ".presence.json", ".wake-owner-marks.json", wakelock.DialogFileName, wakelock.DialogFileName + ".entry", wakelock.DialogFileName + ".dir", wakelock.DialogFileName + "/" + wakelock.DialogFileName + ".entry"} {
		if suffix, ok := strings.CutPrefix(leaf, name+".tmp."); ok {
			pid, nonce, _ := strings.Cut(suffix, ".")
			if name == wakelock.DialogFileName && piDialogNonce.MatchString(nonce) {
				return digits(pid)
			}
			return digits(pid) && len(nonce) == 24 && strings.Trim(nonce, "0123456789abcdef") == ""
		}
	}
	// Every other presence update uses the shared atomic writer.
	return fsq.IsAtomicWriteTempName(leaf, "presence.json")
}

func inspectSelfUpgradeResidue(b *fsq.DeliveryRoot, name string) error {
	data, err := readRecord(b, name)
	if err != nil {
		return err
	}
	var file struct {
		Schema    int                           `json:"schema"`
		Attempts  []selfupgrade.Attempt         `json:"attempts,omitempty"`
		Status    string                        `json:"status,omitempty"`
		Candidate *selfupgrade.RefusedCandidate `json:"candidate,omitempty"`
		UnixTime  int64                         `json:"unix_time,omitempty"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return unsupported(name)
	}
	if file.Schema == 1 && file.Candidate != nil && file.Status != "" && len(file.Attempts) == 0 {
		file.Attempts = []selfupgrade.Attempt{{Status: file.Status, Candidate: *file.Candidate, UnixTime: file.UnixTime}}
	} else if file.Schema != 2 || file.Status != "" || file.Candidate != nil || file.UnixTime != 0 {
		return unsupported(name)
	}
	if selfupgrade.ValidateAttempts(file.Attempts) != nil {
		return unsupported(name)
	}
	if withoutWakeLock(b, path.Dir(name)) {
		return nil // Only the wake that holds the lock can finish an attempt.
	}
	for _, attempt := range file.Attempts {
		if attempt.Status != selfupgrade.AttemptStatusSettled {
			return &unsettledStep{name, "finish or retire the wake self-upgrade attempt before pausing"}
		}
	}
	return nil
}

func bridgeRecord(dir *fsq.DeliveryRoot, root *zapstate.Root, name string) error {
	var err error
	switch name {
	case "bridge/host-id":
		root.Host, err = bridge.LoadHostIDFromDeliveryRoot(dir)
	case "bridge/identity":
		err = bridge.CheckIdentity(dir)
	default:
		p := strings.Split(name, "/")
		switch {
		case len(p) == 3 && (p[1] == "exchange" || p[1] == "pairing"):
			// Pair, sync and the pairing commands leave an empty advisory lock on this host.
			peer, ok := strings.CutSuffix(p[2], ".lock")
			if _, err := xferv3.ParseHost(peer); !ok || err != nil {
				return unsupported(name)
			}
			if data, err := readRecord(dir, name); err != nil || len(data) != 0 {
				return unsettled(name)
			}
		case len(p) == 3 && p[1] == "trusted":
			_, _, err = bridge.LoadTrustedFromDeliveryRoot(dir, p[2])
		case len(p) == 3 && p[1] == "peers":
			hostname, ok := strings.CutSuffix(p[2], ".json")
			var host xferv3.Host
			if !ok {
				return unsupported(name)
			}
			host, err = xferv3.ParseHost(hostname)
			if err == nil {
				_, err = xferv3.LoadPeerFromDeliveryRoot(dir, host)
			}
		case len(p) == 5 && strings.HasPrefix(name, "bridge/ledger/v3/"):
			text, isLock := strings.CutSuffix(p[4], ".lock")
			id, err := xferv3.ParseID(text)
			if err != nil || !strings.HasPrefix(text, p[3]) {
				return unsupported(name)
			}
			if !isLock {
				raw, err := readRecord(dir, name)
				if err != nil || !xferv3.SettledLedger(id, raw) {
					return unsettled(name)
				}
			}
		default:
			return unsettled(name)
		}
	}
	if err != nil {
		return unsupported(name)
	}
	return nil
}
