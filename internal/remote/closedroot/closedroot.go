// Package closedroot answers one question for a tool that moves a queue: does
// the AMQ Remote state of this root still owe the owner something? The state
// itself belongs to one computer. It never travels, so the answer is read
// here, without a lock and without a write.
package closedroot

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/remote/amqio"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
	"github.com/avivsinai/agent-message-queue/internal/remote/requests"
)

const stateDir = "extensions/remote"

// maxRecordBytes bounds one record that is read here. No writer of these
// records reaches it.
const maxRecordBytes = 16 << 20

// repair is the step for a record that cannot be read. No command does it.
const repair = "repair this file or restore it from a copy"

// Refusal says why the state of a root does not permit a move. It names the
// file or the binding and the step that settles it, never message text.
type Refusal struct {
	Path        string // below the root; empty for a binding
	Reason      string
	Unsupported bool // AMQ Remote does not write this path
}

func (r *Refusal) Error() string {
	if r.Path == "" {
		return r.Reason
	}
	return r.Path + ": " + r.Reason
}

// kind is what a known state file means for a move.
type kind int

const (
	unknown  kind = iota
	settled       // no open work is recorded in it
	secret        // a key: checked by name, type and mode, never opened
	envelope      // an outgoing command
	output        // a prepared reply to a relay
	claim         // an imported command; its settlement lies beside it
	journal       // a request that was delivered as mail
	reply         // a prepared answer to a command that came as mail
	socket        // the endpoint's socket, which a crash leaves behind
)

const (
	uuid   = `[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}`
	hash   = `[0-9a-f]{64}`
	target = `[A-Za-z0-9_.:-]+__` + uuid
	link   = `link/[a-z0-9][a-z0-9_-]{0,31}/`
)

// files is the closed list of state files, by path below the state directory.
// A file that is not on it refuses the move: what it owes is not known.
var files = []struct {
	name *regexp.Regexp
	kind kind
}{
	{exact(`(manifest|adapters|refusals|relay-status)\.json|manifest\.json\.lock`), settled},
	{exact(`up\.log(\.1|\.lock)?|\.selfupgrade\.remote\.(json|lock)`), settled},
	{exact(`endpoint\.sock`), socket},
	{exact(`v1/owner\.lock|v1/requests/[A-Za-z0-9_.:-]+/` + target + `\.json`), settled}, // the request store reads its records
	{exact(`sender/\.lock|sender/inflight/` + target + `\.lock`), settled},
	{exact(`sender/` + target + `\.json`), envelope},
	{exact(`shares/[^/]+/buzz/(ingress/` + hash + `\.settled|receipts/` + hash + `)\.json`), settled},
	{exact(`shares/[^/]+/buzz/ingress/` + hash + `\.json`), claim},
	{exact(`shares/[^/]+/buzz/outbox/` + hash + `\.json`), output},
	{exact(`keys/[^/]+/body\.key|` + link + `(device\.key|local_key\.json|consent_keys\.json)`), secret},
	{exact(`keys/[^/]+/(body\.pub|share(\.pending|\.staged)?\.json)|activity/[^/]+/` + hash + `\.seq`), settled},
	{exact(`link/(store_id|pages\.json|retired/link-[0-9a-f]{16})`), settled},
	{exact(link + `((link|grants|status|events_cursor)\.json|(consent_keys|grants)\.json\.lock)`), settled},
	{exact(`mailbox/[^/]+/amqr1h?_[a-z0-9]+(\.outcome\.json|\.lock)`), settled},
	{exact(`mailbox/[^/]+/amqr1h?_[a-z0-9]+\.json`), journal},
}

var (
	dirs = exact(`v1(/requests(/[^/]+)?)?|sender(/inflight)?|shares(/[^/]+(/buzz(/(ingress|outbox|receipts))?)?)?|` +
		`keys(/[^/]+)?|activity(/[^/]+)?|link(/retired|/[a-z0-9][a-z0-9_-]{0,31})?|mailbox(/[^/]+)?`)
	replies = exact(`replies/[^/.][^/]*\.json`)
)

func exact(pattern string) *regexp.Regexp { return regexp.MustCompile(`^(?:` + pattern + `)$`) }

// InspectClosedRoot reports whether AMQ Remote was used with one queue root,
// the base root or a session root, and refuses while it still owes something:
// open or undelivered work, a session that is still served, or a record that
// it cannot read. The caller holds root and has no running writer in it.
func InspectClosedRoot(root *fsq.DeliveryRoot) (used bool, err error) {
	s := &scan{root: root, option: " --root " + hookfile.ShellQuote(root.Base())}
	if err := s.work(); err != nil {
		return false, err
	}
	bound, err := s.bindings()
	return s.used || bound, err
}

// CheckIdle checks for pending work while a queue is still served. A mailbox
// binding alone is harmless, but an unresolved native run can still be active.
// The caller must separately rule out a direct binding to the target chat.
func CheckIdle(root *fsq.DeliveryRoot) error {
	return (&scan{root: root, live: true}).work()
}

func (s *scan) work() error {
	// An open request also has an open journal; its own refusal says more.
	if err := s.requests(); err != nil {
		return err
	}
	if err := s.state(stateDir, fileKind, dirs); err != nil {
		return err
	}
	seats, err := s.root.ReadDir("agents")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, seat := range seats {
		if !seat.IsDir() {
			continue
		}
		if err := s.state(path.Join("agents", seat.Name(), stateDir), replyKind, exact(`replies`)); err != nil {
			return err
		}
	}
	return s.root.VerifyBase()
}

type scan struct {
	root   *fsq.DeliveryRoot
	option string // the --root option of a command for this root
	used   bool
	live   bool
}

func fileKind(name string) kind {
	for _, f := range files {
		if f.name.MatchString(name) {
			return f.kind
		}
	}
	return unknown
}

func replyKind(name string) kind {
	if replies.MatchString(name) {
		return reply
	}
	return unknown
}

// state checks one state directory; an absent one owes nothing.
func (s *scan) state(base string, classify func(string) kind, known *regexp.Regexp) error {
	if _, err := s.root.Lstat(base); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return s.walk(base, "", classify, known)
}

func (s *scan) walk(base, dir string, classify func(string) kind, known *regexp.Regexp) error {
	entries, err := s.root.ReadDir(path.Join(base, dir))
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := path.Join(dir, entry.Name())
		rel := path.Join(base, name)
		info, err := s.root.Lstat(rel)
		if err != nil {
			return err
		}
		if info.IsDir() && known.MatchString(name) {
			if err := s.walk(base, name, classify, known); err != nil {
				return err
			}
			continue
		}
		s.used = true
		k, unpublished := classify(name), false
		// A writer that was killed before its rename leaves a staging name.
		if final, ok := stagedFor(entry.Name()); k == unknown && ok {
			k, unpublished = classify(path.Join(dir, final)), true
		} else if k == unknown && fsq.IsCreateNewTempName(entry.Name()) {
			k, unpublished = settled, true
		}
		switch {
		case k == socket && info.Mode().Type() == os.ModeSocket:
			continue
		case k == unknown || k == socket || !info.Mode().IsRegular():
			return &Refusal{Path: rel, Unsupported: true, Reason: "AMQ Remote does not write this path; move it out of the queue folder and run the command again"}
		case k == secret && runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0:
			return &Refusal{Path: rel, Reason: "other users can read this key; run chmod 600 on it"}
		case unpublished:
			continue // no reader opens it
		}
		if reason, err := s.owed(k, rel); err != nil {
			return &Refusal{Path: rel, Reason: "this record cannot be read; " + repair}
		} else if reason != "" {
			return &Refusal{Path: rel, Reason: reason}
		}
	}
	return nil
}

// stagedFor returns the final name of the staging name of an atomic write.
func stagedFor(name string) (string, bool) {
	cut := strings.LastIndex(name, ".tmp-")
	if cut < 2 || !fsq.IsAtomicWriteTempName(name, name[1:cut]) {
		return "", false
	}
	return name[1:cut], true
}

// owed returns what the record at rel still owes, or "". Each case decodes
// only the field that its writer sets when the work is done.
func (s *scan) owed(k kind, rel string) (string, error) {
	switch k {
	case envelope:
		var r struct{ State string }
		if err := s.decode(rel, &r); err != nil {
			return "", err
		}
		switch r.State {
		case "dispatched", "expired", "failed":
			return "", nil
		case "pending":
			return "this command was not sent to its session; " + s.run("when the command is sent"), nil
		}
		return "", fmt.Errorf("unknown state")
	case output:
		return s.done(rel, "accepted", "the relay did not accept this reply; "+s.run("if its session is not attached, attach the same session again; when the relay has the reply"))
	case reply:
		var r struct{ To string }
		if err := s.decode(rel, &r); err != nil {
			return "", err
		}
		// An answer to the mailbox of AMQ Remote itself has no reader. Older
		// versions recorded such answers, and no version delivers them now.
		// The rule also accepts an answer for a caller in another session or
		// project whose handle is equal to the handle of the endpoint, because
		// the row does not name the project.
		handle := strings.Split(rel, "/")[1]
		if r.To != "" && r.To == handle {
			return "", nil
		}
		return s.done(rel, "sent", "this answer was not delivered; "+s.runAs(handle, "when the answer is delivered"))
	case claim:
		settlement := strings.TrimSuffix(rel, ".json") + ".settled.json"
		if _, err := s.root.Lstat(settlement); errors.Is(err, os.ErrNotExist) {
			return "this command from your phone has no result; " + s.run("when the command has a result"), nil
		} else if err != nil {
			return "", err
		}
	case journal:
		var r struct {
			Acked       bool
			Undelivered string
		}
		if err := s.decode(rel, &r); err != nil {
			return "", err
		}
		if !r.Acked && r.Undelivered == "" {
			return "the result of this request was not collected; " + s.run("when the request has its result"), nil
		}
	}
	return "", nil
}

// done reads the boolean that the writer of rel always stores.
func (s *scan) done(rel, field, reason string) (string, error) {
	var record map[string]json.RawMessage
	if err := s.decode(rel, &record); err != nil {
		return "", err
	}
	var ok *bool
	if err := json.Unmarshal(record[field], &ok); err != nil || ok == nil {
		return "", fmt.Errorf("no %s field", field)
	}
	if *ok {
		return "", nil
	}
	return reason, nil
}

func (s *scan) decode(rel string, v any) error {
	f, _, err := s.root.OpenRegularNoFollow(rel)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxRecordBytes+1))
	if err != nil {
		return err
	}
	if len(data) > maxRecordBytes {
		return fmt.Errorf("record exceeds %d bytes", maxRecordBytes)
	}
	return json.Unmarshal(data, v)
}

func (s *scan) run(when string) string { return s.runAs(amqio.DefaultHandle, when) }

// runAs is the step for a record of the endpoint that serves handle. The
// handle goes before the path: a computer that does not know the path cuts the
// command there.
func (s *scan) runAs(handle, when string) string {
	me := ""
	if handle != amqio.DefaultHandle && fsq.ValidateHandle(handle) == nil {
		me = " --me " + handle
	}
	return "run amq-remote up" + me + s.option + "; " + when + ", stop amq-remote"
}

// requests refuses a request that is open, or whose last state did not reach
// the one who asked.
func (s *scan) requests() error {
	const dir = stateDir + "/v1/requests"
	if _, err := s.root.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	store, err := requests.OpenReadOnly(s.root.DisplayPath(stateDir))
	if err != nil {
		return err
	}
	records, poison, err := store.ListWithPoison()
	if err != nil {
		return err
	}
	unreadable := func(rel string) error {
		return &Refusal{Path: rel, Reason: "this request cannot be read; " + repair}
	}
	if len(poison) > 0 {
		return unreadable(path.Join(dir, poison[0].Key.CreatorHost, filepath.Base(poison[0].Path)))
	}
	files, err := s.requestFiles(dir)
	if err != nil {
		return err
	}
	byName := make(map[string]*requests.Record, len(records))
	for _, r := range records {
		byName[path.Join(dir, r.CreatorHost, r.TargetID+"__"+r.RequestID+".json")] = r
	}
	for _, rel := range files {
		// Only names of real files are printed, never text from a record.
		r := byName[rel]
		if r == nil {
			return unreadable(rel)
		}
		// Each reason names the long ref once: another computer prints at most
		// 512 bytes of a refusal, and the command must fit.
		ref := protocol.EncodeRef(r.CreatorHost, r.TargetID, r.RequestID)
		var reason string
		switch {
		case r.State == protocol.StateUncertain:
			reason = "it is not known if this request ran; run amq-remote up" + s.option + "; run amq-remote requests release " + ref + " --yes with the same --root (only a Claude Code session that is attached can do this); then stop amq-remote"
		case r.State == protocol.StateReceived || r.State == protocol.StateDispatching || r.State == protocol.StateRunning:
			reason = "this request is " + string(r.State) + "; run amq-remote up" + s.option + "; answer the request, or run amq-remote cancel " + ref + " with the same --root; then stop amq-remote"
		case !r.State.Terminal():
			return unreadable(rel)
		case s.live && (r.OwesCancel() || r.OwesResult()):
			reason = "this request has an unresolved native run"
		case r.PublishedRevision < r.Revision || len(r.OwedOutcomes) > 0:
			reason = "the result of request " + ref + " was not delivered; " + s.run("when the result is delivered")
		default:
			continue
		}
		return &Refusal{Path: rel, Reason: reason}
	}
	return s.root.VerifyBase()
}

// requestFiles lists the record files below dir. The walk of the state
// directory refuses every other name there.
func (s *scan) requestFiles(dir string) ([]string, error) {
	hosts, err := s.root.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, host := range hosts {
		if !host.IsDir() {
			continue
		}
		records, err := s.root.ReadDir(path.Join(dir, host.Name()))
		if err != nil {
			return nil, err
		}
		for _, record := range records {
			name := path.Join("v1/requests", host.Name(), record.Name())
			if !record.IsDir() && fileKind(name) == settled {
				files = append(files, path.Join(stateDir, name))
			}
		}
	}
	return files, nil
}

// bindings refuses a session of this root that AMQ Remote still serves. An
// endpoint of another root can serve it, so no lock in this root shows it.
// Detach is the owner's decision to end the channel.
func (s *scan) bindings() (used bool, err error) {
	list, unreadable, err := binding.ListWithUnreadable()
	if err != nil {
		return false, fmt.Errorf("cannot read the AMQ Remote bindings: %w", err)
	}
	if len(unreadable) > 0 {
		return false, &Refusal{Reason: fmt.Sprintf("the AMQ Remote binding %q cannot be read, so it is not known if it still connects a session of this project; make the file readable, or move it out of its folder, and run the command again", unreadable[0])}
	}
	ours := func(b binding.Binding) bool {
		return binding.SameRoot(b.Root, s.root.Base()) || binding.SameRoot(b.Seat.Root, s.root.Base())
	}
	for _, b := range list {
		if !ours(b) {
			continue
		}
		if state, evidence := b.Liveness(); state != binding.Ended {
			return false, &Refusal{Reason: fmt.Sprintf("AMQ Remote still connects the session %s (%s); answer open owner messages, then run amq-remote detach --name %s", b.Name, evidence, b.Name)}
		}
		used = true
	}
	removed, err := binding.Tombstones()
	if err != nil {
		return false, fmt.Errorf("cannot read the AMQ Remote bindings: %w", err)
	}
	for _, b := range removed {
		used = used || ours(b)
	}
	return used, nil
}
