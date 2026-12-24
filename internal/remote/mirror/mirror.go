// Package mirror is the view of a session's turns in its Buzz channel.
// Render makes the one post that shows a turn, running or ended. It is pure:
// no clock, file or network. The machine agent's tick reads the turns through
// package sessionlog, claims each post and sends it.
package mirror

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
	"github.com/avivsinai/agent-message-queue/internal/remote/sessionlog"
)

// cutNote ends an answer that was cut.
const cutNote = "… (cut; the full answer is in the session)"

// Render is the one post that shows t:
//
//	▶ <cause>
//	<mark> <N tools (names)> · <duration>
//	<final assistant text>
//
// A turn that still runs (no End) shows the first two lines only; a running
// turn the user interrupted shows as interrupted. A turn that answered Buzz
// (Answered) also shows the first two lines only: the carrier posts that
// answer as its own top-level post in the same channel.
func Render(t sessionlog.Turn) string {
	var b strings.Builder
	b.WriteString("▶ " + t.Cause + "\n")
	mark := endMark(t.End)
	if t.End == "" && t.Halted {
		mark = endMark(sessionlog.EndInterrupted)
	}
	parts := []string{mark}
	if n := toolTotal(t.Tools); n > 0 {
		names := make([]string, 0, len(t.Tools))
		for _, c := range t.Tools {
			if c.N > 1 {
				names = append(names, fmt.Sprintf("%s ×%d", c.Name, c.N))
			} else {
				names = append(names, c.Name)
			}
		}
		unit := "tools"
		if n == 1 {
			unit = "tool"
		}
		parts = append(parts, fmt.Sprintf("%d %s (%s)", n, unit, strings.Join(names, ", ")))
	}
	if t.StartTS > 0 && t.LastTS >= t.StartTS {
		parts = append(parts, (time.Duration(t.LastTS-t.StartTS) * time.Millisecond).Round(time.Second).String())
	}
	b.WriteString(parts[0])
	for i, p := range parts[1:] {
		if i == 0 && t.End == sessionlog.EndDone {
			b.WriteString(" " + p)
			continue
		}
		b.WriteString(" · " + p)
	}
	if text := t.Text; text != "" && t.End != "" && !t.Answered {
		b.WriteString("\n" + cut(text))
	}
	if t.Earlier > 0 {
		fmt.Fprintf(&b, "\n(+%d earlier turns not shown)", t.Earlier)
	}
	return Unmention(b.String())
}

// Fingerprint identifies everything Render shows of t except the elapsed
// time: a post changed exactly when its fingerprint did.
func Fingerprint(t sessionlog.Turn) string {
	t.StartTS, t.LastTS = 0, 0
	sum := sha256.Sum256([]byte(Render(t)))
	return hex.EncodeToString(sum[:])
}

// wordJoiner is invisible and is not a name character.
const wordJoiner = "\u2060"

// Unmention puts a word joiner after each "@" that starts a word, so a post
// never mentions anyone. Buzz reads "@name" after a space or at the start
// as a mention: it refuses a post whose name matches no channel member, and
// pings a member whose name matches.
func Unmention(s string) string {
	var b strings.Builder
	for i, r := range s {
		b.WriteRune(r)
		if r == '@' && (i == 0 || strings.IndexByte(" \t\n\v\f\r", s[i-1]) >= 0) {
			b.WriteString(wordJoiner)
		}
	}
	return b.String()
}

// openFence returns the length of an unclosed backtick fence. A fence starts
// after at most three spaces and its info string has no backtick; its closing
// line has only whitespace after it.
func openFence(s string) int {
	fence := 0
	for line := range strings.Lines(s) {
		start := 0
		for start < len(line) && line[start] == ' ' {
			start++
		}
		end := start
		for end < len(line) && line[end] == '`' {
			end++
		}
		n := end - start
		switch {
		case start > 3 || n < 3:
		case fence == 0 && !strings.Contains(line[end:], "`"):
			fence = n
		case n >= fence && strings.TrimSpace(line[end:]) == "":
			fence = 0
		}
	}
	return fence
}

func endMark(kind string) string {
	switch kind {
	case "":
		return "… running"
	case sessionlog.EndDone:
		return "✓"
	case sessionlog.EndSessionEnded, sessionlog.EndSessionCleared, sessionlog.EndMirrorOff:
		return "■ ended (" + kind + ")"
	}
	return "✗ " + kind
}

func toolTotal(tools []sessionlog.ToolCount) int {
	n := 0
	for _, c := range tools {
		n += c.N
	}
	return n
}

// cut bounds an answer at TextMax bytes (CutAt).
func cut(text string) string { return CutAt(text, sessionlog.TextMax) }

// CutAt bounds text at limit bytes, at a line end where one falls inside the
// bound, closes an open code fence, and ends it with the cut note. Text
// within limit is returned as is; a limit of zero leaves the note alone.
func CutAt(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	end := max(limit, 0)
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	if i := strings.LastIndexByte(text[:end], '\n'); i > 0 {
		end = i
	}
	kept := strings.TrimRight(text[:end], "\n")
	if fence := openFence(kept); fence > 0 {
		kept += "\n" + strings.Repeat("`", fence)
	}
	if kept == "" {
		return cutNote
	}
	return kept + "\n" + cutNote
}

// Root is the mirror's state directory, beside the binding file:
// ~/.amq/remote/mirror. Each binding has a directory below it.
func Root() (string, error) {
	path, err := binding.Path()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(path), "mirror"), nil
}

// Mode selects which turns the mirror posts.
type Mode string

const (
	ModeOn  Mode = "on"
	ModeOff Mode = "off"
)

// Each marker records an explicit choice. No marker means the off default.
// The legacy people marker also reads off; the next mode write removes it.
const (
	onFile           = "on"
	offFile          = "off"
	legacyPeopleFile = "people"
)

// ModeOf reports the mirror mode of the binding whose mirror directory is dir.
// Positive on evidence is necessary but not sufficient: a concurrent off
// decision may have installed an exclusion since that evidence was read.
// Every missing or ambiguous exclusion read therefore defaults off.
func ModeOf(dir string) Mode {
	on, err := regularMarker(dir, onFile)
	if err != nil {
		return ModeOff
	}
	legacyOn := false
	if !on {
		// Before the on marker existed, every explicit mode decision wrote
		// switched, including off and people. Read it directly: presence checked
		// before a read is not positive evidence if a cleanup removes the file
		// between the calls.
		raw, err := fsq.ReadRegularNoFollowBounded(filepath.Join(dir, switchedFile), 64)
		switch {
		case err == nil:
			var at time.Time
			if err := at.UnmarshalText(bytes.TrimSpace(raw)); err != nil {
				return ModeOff
			}
			legacyOn = true
		case !errors.Is(err, os.ErrNotExist):
			return ModeOff
		}
	}
	if !on && !legacyOn {
		return ModeOff
	}
	for _, exclusion := range []string{offFile, legacyPeopleFile} {
		present, err := regularMarker(dir, exclusion)
		if err != nil || present {
			return ModeOff
		}
	}
	return ModeOn
}

func regularMarker(dir, name string) (bool, error) {
	fi, err := os.Lstat(filepath.Join(dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !fi.Mode().IsRegular() {
		return false, fmt.Errorf("mirror marker %s is not a regular file", name)
	}
	return true, nil
}

func marker(dir, name string) bool {
	present, _ := regularMarker(dir, name)
	return present
}

// switchedFile holds when the decision that set the current switch was
// made (RFC 3339). Without it an off marker holds the decision it fenced;
// legacy empty off markers use their modification time. switchLockFile
// serializes the switch.
const (
	switchedFile   = "switched"
	switchLockFile = switchedFile + ".lock"
)

// SetMode sets the mirror mode from this machine's terminal, as a decision now.
// The machine agent reads it every tick: off still folds but queues nothing,
// so turning on posts no turn from the off time.
func SetMode(name string, mode Mode) error {
	_, err := setSwitch(name, mode, time.Time{})
	return err
}

// SwitchMode applies an owner's mode decision made at at, unless a later
// decision already set the mode. A zero time applies nothing.
func SwitchMode(name string, mode Mode, at time.Time) (applied bool, err error) {
	if at.IsZero() {
		return false, nil
	}
	return setSwitch(name, mode, at)
}

// setSwitch records off and the decision time before it enables on, under
// the switch lock. An on that cannot record its decision stays off, so an
// older signed decision cannot enable it later. A zero at is a terminal
// decision: made now, and never before the current one; it applies over an
// unreadable decision time and replaces it. An owner decision is refused
// while that time is unreadable.
func setSwitch(name string, mode Mode, at time.Time) (applied bool, err error) {
	switch mode {
	case ModeOn, ModeOff:
	default:
		return false, fmt.Errorf("invalid mirror mode %q", mode)
	}
	dir, err := DirFor(name)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	err = lock.WithExclusiveFileLock(filepath.Join(dir, switchLockFile), func() error {
		since, err := switchedAt(dir)
		switch {
		case err != nil && !at.IsZero():
			return err
		case at.IsZero():
			at = time.Now()
			if at.Before(since) {
				at = since
			}
		case !at.After(since):
			return nil
		}
		stamp, err := at.UTC().MarshalText()
		if err != nil {
			return err
		}
		// Publish the stamped protective off atomically before any marker
		// cleanup or decision rewrite. No failure can leave an empty marker
		// whose filesystem mtime predates this attempted decision.
		if mode != ModeOn || ModeOf(dir) != ModeOn {
			if _, err := fsq.WriteStateFile(filepath.Dir(dir), filepath.Join(filepath.Base(dir), offFile), stamp, 0o600); err != nil {
				return err
			}
			if err := writeMarker(dir, onFile, false); err != nil {
				return err
			}
			if err := writeMarker(dir, legacyPeopleFile, false); err != nil {
				return err
			}
		}
		if _, err := fsq.WriteStateFile(filepath.Dir(dir), filepath.Join(filepath.Base(dir), switchedFile), stamp, 0o600); err != nil {
			return err
		}
		if mode == ModeOff {
			// The protective off above already wrote the marker and removed on.
			applied = true
			return nil
		}
		if ModeOf(dir) != ModeOn {
			if err := writeMode(dir, mode); err != nil {
				return err
			}
		}
		applied = true
		return nil
	})
	return applied, err
}

// switchedAt returns the later valid decision recorded by the switch and
// protective off. Failed replacements can leave either record older than the
// other. Empty legacy off markers use mtime only when no switch record
// survives. Invalid records fail closed.
func switchedAt(dir string) (time.Time, error) {
	switchRaw, switchErr := fsq.ReadRegularNoFollowBounded(filepath.Join(dir, switchedFile), 64)
	if switchErr != nil && !errors.Is(switchErr, os.ErrNotExist) {
		return time.Time{}, fmt.Errorf("mirror switch time: %w", switchErr)
	}
	offRaw, offErr := fsq.ReadRegularNoFollowBounded(filepath.Join(dir, offFile), 64)
	if offErr != nil && !errors.Is(offErr, os.ErrNotExist) {
		return time.Time{}, fmt.Errorf("mirror switch fence: %w", offErr)
	}
	var switchTime, offTime time.Time
	if switchErr == nil {
		if err := switchTime.UnmarshalText(bytes.TrimSpace(switchRaw)); err != nil {
			return time.Time{}, fmt.Errorf("mirror switch time: %w", err)
		}
	}
	switch {
	case offErr == nil && len(offRaw) != 0:
		if err := offTime.UnmarshalText(bytes.TrimSpace(offRaw)); err != nil {
			return time.Time{}, fmt.Errorf("mirror switch fence: %w", err)
		}
	case offErr == nil && switchErr != nil:
		fi, err := os.Lstat(filepath.Join(dir, offFile))
		if err != nil {
			return time.Time{}, fmt.Errorf("mirror switch fence: %w", err)
		}
		offTime = fi.ModTime()
	}
	if offTime.After(switchTime) {
		return offTime, nil
	}
	return switchTime, nil
}

func writeMode(dir string, mode Mode) error {
	// Keep off present until on exists. It also overrides a legacy people
	// marker, which every explicit mode write removes.
	if err := writeMarker(dir, offFile, true); err != nil {
		return err
	}
	if mode == ModeOn {
		if err := writeMarker(dir, onFile, true); err != nil {
			return err
		}
	} else if err := writeMarker(dir, onFile, false); err != nil {
		return err
	}
	if err := writeMarker(dir, legacyPeopleFile, false); err != nil {
		return err
	}
	if mode == ModeOff {
		return nil
	}
	return writeMarker(dir, offFile, false)
}

func writeMarker(dir, file string, present bool) error {
	path := filepath.Join(dir, file)
	if !present {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		fi, statErr := os.Lstat(path)
		if statErr != nil {
			return statErr
		}
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("mirror marker %s is not a regular file", path)
		}
		return nil
	}
	if err != nil {
		return err
	}
	return f.Close()
}

// DirFor is binding name's mirror directory; it is not created.
func DirFor(name string) (string, error) {
	if name != binding.LegacyName {
		if err := binding.ValidName(name); err != nil {
			return "", err
		}
	}
	root, err := Root()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, name), nil
}

// ClearState removes an ended binding's mirror state from its directory dir
// but keeps the mode files (the markers, the switch time and its lock), so
// a session that attaches again under the same name keeps the mode it chose
// and the owner-decision time rule. A directory with no mode file left is
// removed. It removes all it can and returns the first error.
//
// SHORTCUT: the mode stays in the run-state directory, so the machine
// agent's sweep reads each kept directory again on every mirror tick (about
// 10 syscalls each; bounded, like binding tombstones, by the distinct binding
// names). If ended names reach the hundreds, move the mode files to their own
// directory outside Root and let the sweep remove the whole directory again.
func ClearState(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	kept := false
	var first error
	for _, e := range entries {
		switch e.Name() {
		case onFile, offFile, legacyPeopleFile, switchedFile, switchLockFile:
			kept = true
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil && first == nil {
			first = err
		}
	}
	if kept || first != nil {
		return first
	}
	return os.Remove(dir)
}

// msgIDRe matches what a native carrier sends a request as: a frame msg_id,
// or a request reference.
var msgIDRe = regexp.MustCompile(`^(?:[0-9a-f-]{1,64}|` + protocol.RefPrefix + `[a-z2-7]{16,` + strconv.Itoa(protocol.MaxRefLen) + `})$`)

// RecordCarried records, synced, that the native carrier of binding name
// sends a frame with msgID. It is written before the frame is sent, so a
// transcript line with that msg_id always finds it.
func RecordCarried(name, msgID string) error {
	if !msgIDRe.MatchString(msgID) {
		return fmt.Errorf("msg_id %q is not a frame msg_id or a request reference", msgID)
	}
	dir, err := DirFor(name)
	if err != nil {
		return err
	}
	dir = filepath.Join(dir, "carrier")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	_, err = fsq.CreateNewFile(filepath.Join(dir, msgID), nil, 0o600)
	return err
}

// CarriedIn is the Carried of the mirror directory dir.
func CarriedIn(dir string) sessionlog.Carried {
	return func(msgID string) bool {
		if !msgIDRe.MatchString(msgID) {
			return false
		}
		fi, err := os.Lstat(filepath.Join(dir, "carrier", msgID))
		return err == nil && fi.Mode().IsRegular()
	}
}
