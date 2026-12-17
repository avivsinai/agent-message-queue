package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
	"golang.org/x/term"
)

func zapRunReconcile(args []string) int {
	if len(args) != 1 && len(args) != 3 || strings.HasPrefix(args[0], "-") {
		zapUsage()
		return 2
	}
	action, digest := "", ""
	if len(args) == 3 {
		action, digest = args[1], args[2]
		if action != "--archive-all" && action != "--discharge" || len(digest) != 64 || strings.Trim(digest, "0123456789abcdef") != "" {
			zapUsage()
			return 2
		}
		if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
			fmt.Fprintln(os.Stderr, "reconciliation requires an owner terminal")
			return 6
		}
	}
	err := zapslot.Reconcile(args[0], func(b, c *fsq.DeliveryRoot, m zapgate.Marker, tx string) (bool, error) {
		return reconcileCheckpoint(b, c, m, tx, action, digest)
	})
	if err != nil {
		return rootError(err, false)
	}
	if action == "--discharge" {
		fmt.Println("discharged, gate open. No messages were sent.")
	}
	return 0
}

type recoveryRecord struct {
	Env         string   `json:"env"`
	Incarnation string   `json:"incarnation"`
	Tx          string   `json:"tx"`
	Digest      string   `json:"digest"`
	Unknown     []string `json:"outcome_unknown"`
}

func checkpointPath(e zapstate.Entry) string {
	if e.Root == "base" {
		return e.Path
	}
	return filepath.Join(strings.TrimPrefix(e.Root, "session/"), e.Path)
}

func unknownMail(e zapstate.Entry) bool {
	return e.Origin != nil && e.Origin.Leaf == string(fsq.MailboxInboxNew)
}

func writeCheckpoint(w io.Writer, b *fsq.DeliveryRoot, manifest *zapstate.Manifest) (string, error) {
	return zapstate.Write(w, manifest, func(e zapstate.Entry) ([]byte, error) { return readRecord(b, checkpointPath(e)) }, archiveClassify)
}

func saveCheckpoint(b, c *fsq.DeliveryRoot, manifest *zapstate.Manifest, name, digest string) error {
	token, err := zapRandomID()
	if err != nil {
		return err
	}
	tmp := ".checkpoint-" + token
	if err := c.CreateExclusiveStream(tmp, 0400, func(w io.Writer) error {
		got, err := writeCheckpoint(w, b, manifest)
		if err != nil {
			return err
		}
		if got != digest {
			return unsettled("checkpoint digest changed")
		}
		return nil
	}); err != nil {
		return err
	}
	if err := c.RenameNoReplace(tmp, name); err != nil {
		_ = c.Remove(tmp)
		return err
	}
	return c.SyncDir(".")
}

func readCheckpoint(c *fsq.DeliveryRoot, name string, visit func(zapstate.Entry, []byte) error) (*zapstate.Manifest, string, error) {
	f, info, err := c.OpenRegularNoFollow(name)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = f.Close() }()
	if !fsq.SingleLink(info) || info.Mode().Perm() != 0400 {
		return nil, "", unsupported(name)
	}
	return zapstate.Read(f, visit, archiveClassify)
}

// A partial retirement may only remove archived records. Roster bytes and
// membership must survive every step, including a replay after a crash.
func retirementPlan(live, saved *zapstate.Manifest) ([]zapstate.Entry, error) {
	if live.Env != saved.Env || live.Incarnation != saved.Incarnation || !reflect.DeepEqual(live.Roots, saved.Roots) {
		return nil, unsettled("checkpoint family changed")
	}
	expected := make(map[string]zapstate.Entry, len(saved.Entries))
	for _, e := range saved.Entries {
		expected[checkpointPath(e)] = e
	}
	var remove []zapstate.Entry
	for _, e := range live.Entries {
		path := checkpointPath(e)
		if !reflect.DeepEqual(e, expected[path]) {
			return nil, unsettled(path)
		}
		if e.Class != "roster" {
			remove = append(remove, e)
		}
		delete(expected, path)
	}
	for path, e := range expected {
		if e.Class == "roster" {
			return nil, unsettled(path)
		}
	}
	return remove, nil
}

func recoveryFile(c *fsq.DeliveryRoot, name string, want []byte, create bool) (bool, error) {
	info, err := c.Lstat(name)
	if os.IsNotExist(err) {
		if !create {
			return false, nil
		}
		if err := c.WriteFileWholeExclusive(".", name, want, 0400); err != nil {
			return false, err
		}
		info, err = c.Lstat(name)
	}
	if err != nil {
		return false, err
	}
	if info.Mode().Perm() != 0400 || info.Size() != int64(len(want)) {
		return false, unsettled(name)
	}
	got, err := c.ReadRegularNoFollow(name)
	if err != nil || !bytes.Equal(got, want) {
		return false, unsettled(name)
	}
	if !fsq.SingleLink(info) {
		if err := finishRecoveryLink(c, name, info); err != nil {
			return false, err
		}
	}
	return true, nil
}

// WriteFileWholeExclusive publishes a synced temporary file by hard link.
// Only the exact temporary alias of the verified record can be retired.
func finishRecoveryLink(c *fsq.DeliveryRoot, name string, info os.FileInfo) error {
	entries, err := c.ReadDir(".")
	if err != nil {
		return err
	}
	prefix := "." + name + ".tmp-"
	var tmp string
	for _, entry := range entries {
		path := entry.Name()
		if path == name || entry.IsDir() {
			continue
		}
		other, err := c.Lstat(path)
		if err != nil {
			return err
		}
		if !os.SameFile(info, other) {
			continue
		}
		suffix, ok := strings.CutPrefix(path, prefix)
		stamp, err := strconv.ParseInt(suffix, 10, 64)
		if !ok || err != nil || stamp <= 0 || strconv.FormatInt(stamp, 10) != suffix || fsq.LinkCount(info) != 2 {
			return fmt.Errorf("UNSETTLED_STATE: recovery file %q also linked at %q; inspect both paths before retrying", name, path)
		}
		tmp = path
	}
	if tmp == "" {
		return fmt.Errorf("UNSETTLED_STATE: inspect links to %q outside the control directory before retrying", name)
	}
	if err := c.Remove(tmp); err != nil {
		return err
	}
	current, err := c.Lstat(name)
	if err != nil {
		return err
	}
	if !os.SameFile(info, current) || !fsq.SingleLink(current) {
		return unsettled(name)
	}
	return c.SyncDir(".")
}

// Each resend is a new owner message to just this mailbox. Never reuse a
// sender identity, approval, receipt, reference or other action metadata.
func processUnknown(c *fsq.DeliveryRoot, archive, digest string, create bool) error {
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	_, got, err := readCheckpoint(c, archive, func(e zapstate.Entry, data []byte) error {
		if !unknownMail(e) {
			return nil
		}
		msg, err := format.ParseMessage(data)
		if err != nil {
			return err
		}
		file := "body-" + e.SHA256
		ok, err := recoveryFile(c, file, []byte(msg.Body), create)
		if err != nil {
			return err
		}
		if !ok {
			return unsettled(file)
		}
		if create {
			return nil
		}
		o := e.Origin
		fmt.Printf("outcome-unknown root=%q mailbox=%q id=%q subject=%q archive=%q entry=%q\n", o.Namespace, o.Mailbox, o.ID, msg.Header.Subject, filepath.Join(c.Base(), archive), checkpointPath(e))
		if strings.IndexFunc(o.Namespace+c.Base(), func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
			return unsupported("control character in recovery path")
		}
		subject := strings.Map(func(r rune) rune {
			if !unicode.IsPrint(r) {
				return ' '
			}
			return r
		}, msg.Header.Subject)
		route := quote(o.Namespace)
		if e.Root != "base" {
			session := quote(strings.TrimPrefix(e.Root, "session/"))
			route = quote(filepath.Dir(o.Namespace)) + " --session " + session + " --from-session " + session
		}
		fmt.Printf("amq send --root %s --me user --to %s --subject %s --body %s --allow-empty --allow-self\n", route, quote(o.Mailbox), quote(subject), quote("@"+filepath.Join(c.Base(), file)))
		return nil
	})
	if err != nil {
		return err
	}
	if got != digest {
		return unsettled(archive)
	}
	return nil
}

// The roster is already installed. Keep it byte-for-byte, including its
// creation time. Never infer authority from a mailbox directory.
func checkpointRoster(b *fsq.DeliveryRoot, live *zapstate.Manifest, provision bool) error {
	for _, r := range live.Roots {
		dir := b
		if r.Key != "base" {
			child, err := b.OpenDirectChild(strings.TrimPrefix(r.Key, "session/"))
			if err != nil {
				return err
			}
			defer func() { _ = child.Close() }()
			dir = child
		}
		data, err := readRecord(dir, "meta/config.json")
		if dir != b && os.IsNotExist(err) {
			data, err = readRecord(b, "meta/config.json")
		}
		if err != nil {
			return fmt.Errorf("UNSUPPORTED_STATE: %q needs a plain roster: %w", r.Key, err)
		}
		cfg, err := zapstate.Roster(data)
		if err != nil {
			return err
		}
		for _, agent := range r.Mailboxes {
			if agent != "user" && !slices.Contains(cfg.Agents, agent) {
				return unsupported(r.Key + "/agents/" + agent)
			}
		}
		for _, agent := range cfg.Agents {
			if !slices.Contains(r.Mailboxes, agent) {
				return unsettled(r.Key + "/agents/" + agent)
			}
		}
		if provision {
			for _, agent := range r.Mailboxes {
				if err := dir.EnsureAgentDirsSynced(agent); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func reconcileCheckpoint(b, c *fsq.DeliveryRoot, m zapgate.Marker, tx, action, want string) (bool, error) {
	live, err := familyManifest(b, m, false)
	if err != nil {
		return false, err
	}
	if err := checkpointRoster(b, live, false); err != nil {
		return false, err
	}
	prefix := "recovery-" + m.Incarnation
	archive := prefix + ".tar"
	saved, digest, err := readCheckpoint(c, archive, nil)
	absent := os.IsNotExist(err)
	if absent {
		saved = live
		digest, err = writeCheckpoint(io.Discard, b, live)
	}
	if err != nil {
		return false, err
	}
	remove, err := retirementPlan(live, saved)
	if err != nil {
		return false, err
	}
	record := recoveryRecord{Env: m.Env, Incarnation: m.Incarnation, Tx: tx, Digest: digest}
	for _, e := range saved.Entries {
		if unknownMail(e) {
			record.Unknown = append(record.Unknown, checkpointPath(e))
		}
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return false, err
	}
	phase := func(name string, create bool) (bool, error) {
		return recoveryFile(c, prefix+"-"+name+".json", raw, create)
	}
	complete, err := checkRecoveryJournal(phase, live, saved, absent, len(remove))
	if err != nil {
		return false, err
	}
	fmt.Printf("checkpoint %s transaction %s outcome-unknown %d gate closed/recovery\n", digest, tx, len(record.Unknown))
	if action == "" {
		next := "--archive-all"
		if complete {
			next = "--discharge"
		}
		fmt.Printf("amq-zap reconcile %s %s %s\n", m.Env, next, digest)
		return false, nil
	}
	if want != digest {
		return false, unsettled("checkpoint digest changed")
	}
	if action == "--discharge" {
		if !complete {
			return false, unsettled("archive the checkpoint first")
		}
		fmt.Println("Check each unknown outcome. After discharge, use these optional commands only for work you decide to repeat.")
		if err := processUnknown(c, archive, digest, false); err != nil {
			return false, err
		}
		if _, err := reclaimConfirmation("discharge " + digest); err != nil {
			return false, err
		}
	} else {
		if complete {
			fmt.Println("already archived, gate closed/recovery")
			return false, nil
		}
		fmt.Println("Retire this checkpoint and empty all mailboxes. This does not discharge unknown mail.")
		if _, err := reclaimConfirmation("archive-all " + digest); err != nil {
			return false, err
		}
	}
	// The owner may have spent time reading the report. Check the complete
	// family again before any operation that retires history or opens admission.
	check, err := familyManifest(b, m, false)
	if err != nil {
		return false, err
	}
	if !reflect.DeepEqual(check, live) {
		return false, unsettled("checkpoint changed during confirmation")
	}
	if absent {
		if err := saveCheckpoint(b, c, saved, archive, digest); err != nil {
			return false, err
		}
	}
	if err := c.VerifyBase(); err != nil {
		return false, err
	}
	if err := b.VerifyBase(); err != nil {
		return false, err
	}
	_, verified, err := readCheckpoint(c, archive, nil)
	if err != nil {
		return false, err
	}
	if verified != digest {
		return false, unsettled(archive)
	}
	if err := c.SyncDir("."); err != nil {
		return false, err
	}
	if action == "--discharge" {
		if ok, err := phase("archived", false); err != nil {
			return false, err
		} else if !ok {
			return false, unsettled("missing archive record")
		}
		if _, err := phase("discharged", true); err != nil {
			return false, err
		}
		return true, c.SyncDir(".")
	}
	if err := processUnknown(c, archive, digest, true); err != nil {
		return false, err
	}
	if _, err := phase("retiring", true); err != nil {
		return false, err
	}
	if err := c.SyncDir("."); err != nil {
		return false, err
	}
	if err := retireRecords(b, m, saved, remove); err != nil {
		return false, err
	}
	if _, err := phase("archived", true); err != nil {
		return false, err
	}
	if err := c.SyncDir("."); err != nil {
		return false, err
	}
	fmt.Printf("archived %q, gate closed/recovery\namq-zap reconcile %s --discharge %s\n", filepath.Join(c.Base(), archive), m.Env, digest)
	return false, nil
}

func retireRecords(b *fsq.DeliveryRoot, m zapgate.Marker, saved *zapstate.Manifest, remove []zapstate.Entry) error {
	// Provision first so a mailbox represented only by its last receipt
	// remains a family member across an interrupted removal.
	if err := checkpointRoster(b, saved, true); err != nil {
		return err
	}
	for _, e := range remove {
		name := checkpointPath(e)
		data, err := readRecord(b, name)
		if err != nil {
			return err
		}
		if fmt.Sprintf("%x", sha256.Sum256(data)) != e.SHA256 {
			return unsettled(name)
		}
		if err := b.Remove(name); err != nil {
			return err
		}
	}
	// Also sync leaves whose last removal preceded a crash.
	synced := make(map[string]bool)
	for _, e := range saved.Entries {
		if e.Class != "roster" {
			dir := filepath.Dir(checkpointPath(e))
			if synced[dir] {
				continue
			}
			synced[dir] = true
			if err := b.SyncDir(dir); err != nil {
				return err
			}
		}
	}
	empty, err := familyManifest(b, m, false)
	if err != nil {
		return err
	}
	left, err := retirementPlan(empty, saved)
	if err != nil {
		return err
	}
	if len(left) != 0 {
		return unsettled(checkpointPath(left[0]))
	}
	return nil
}

func checkRecoveryJournal(phase func(string, bool) (bool, error), live, saved *zapstate.Manifest, absent bool, remaining int) (bool, error) {
	started, err := phase("retiring", false)
	if err != nil {
		return false, err
	}
	complete, err := phase("archived", false)
	if err != nil {
		return false, err
	}
	discharged, err := phase("discharged", false)
	if err != nil {
		return false, err
	}
	if absent && started || !started && !reflect.DeepEqual(live, saved) || complete && (!started || remaining > 0) || discharged && !complete {
		return false, unsettled("recovery journal disagrees with checkpoint")
	}
	return complete, nil
}
