// Live-reload helpers + CLI commands for `amq-remote link events …`.
//
// eventsSignature is a content fingerprint of a link's events block so
// linkSet.sync detects a meaningful change and restarts the carrier
// (subscribing, filtering and concurrency all read from the sink; we want
// exactly one active sink per link).
//
// The `amq-remote link events {add,list,remove,off}` subcommands write the
// manifest's link.events block.s they are pure state edits; the next tick()
// (1s cadence, same as shares) picks them up. Writes refuse an unknown link
// name or invalid recipient handle.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/remote/manifest"
)

// eventsSignature is a stable fingerprint of a link's events block, used by
// sync() to decide whether the carrier must restart. The empty string means
// "no subscription, no carrier-side events".
func eventsSignature(l manifest.Link) string {
	if l.Events == nil || !l.Events.Enabled {
		return ""
	}
	data, _ := json.Marshal(l.Events)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}

// eventsEqual returns true when the link's current events block already
// matches the running link's signature.
func eventsEqual(sig string, l manifest.Link) bool { return sig == eventsSignature(l) }

// ---- CLI: amq-remote link events … ----

func cmdLinkEvents(ctx context.Context, args []string) {
	if len(args) == 0 {
		say(io.Discard, "usage: amq-remote link events add|list|remove|off ...")
		osExit2()
		return
	}
	switch args[0] {
	case "add":
		cmdLinkEventsAdd(ctx, args[1:])
	case "list":
		cmdLinkEventsList(ctx, args[1:])
	case "remove":
		cmdLinkEventsRemove(ctx, args[1:])
	case "off":
		cmdLinkEventsOff(ctx, args[1:])
	default:
		say(io.Discard, "link events: unknown subcommand %q (want add|list|remove|off)", args[0])
		osExit2()
	}
}

// linkEventsFlags pulls the per-link selector that every events subcommand
// shares plus its edit tree.
type linkEventsFlags struct {
	root     string
	stateDir string
	linkName string
	// add
	to      multiStringFlag
	sources multiStringFlag
	kinds   multiStringFlag
	actors  multiStringFlag
	notify  string
	window  int
	maxPer  int
}

func newLinkEventsFlags(fs *flag.FlagSet, f *linkEventsFlags) {
	fs.StringVar(&f.root, "root", defaultRoot(), "AMQ root for seat mail delivery")
	fs.StringVar(&f.stateDir, "state-dir", defaultStateDir(), "endpoint state directory")
	fs.StringVar(&f.linkName, "link", "", "manifest link name (required)")
	fs.Var(&f.to, "to", "add: recipient seat handle (repeatable)")
	fs.Var(&f.sources, "sources", "add: comma-separated sources filter (repeatable)")
	fs.Var(&f.kinds, "kinds", "add: comma-separated event-kind filter (repeatable)")
	fs.Var(&f.actors, "actors", "add: comma-separated actor allow-list (repeatable)")
	fs.StringVar(&f.notify, "notify", manifest.EventNotifyPassive, "add: wake or passive")
	fs.IntVar(&f.window, "batch-window-seconds", 60, "add: batch flusher window (seconds)")
	fs.IntVar(&f.maxPer, "max-events-per-mail", 20, "add: per-mail cap before an early flush")
}

func cmdLinkEventsAdd(_ctx context.Context, args []string) {
	fs := flag.NewFlagSet("link events add", flag.ExitOnError)
	f := linkEventsFlags{}
	newLinkEventsFlags(fs, &f)
	_ = fs.Parse(args)
	if f.linkName == "" {
		say(io.Discard, "link events add: --link is required")
		osExit2()
		return
	}
	if len(f.to) == 0 {
		say(io.Discard, "link events add: --to <seat> is repeatable and required")
		osExit2()
		return
	}
	for _, h := range f.to {
		if !manifest.ValidEventRecipient(h) {
			say(io.Discard, "link events add: invalid recipient handle %q", h)
			osExit2()
			return
		}
	}
	sub := manifest.EventSubscription{
		To:      []string(f.to),
		Sources: expandCSV(f.sources),
		Kinds:   expandCSV(f.kinds),
		Actors:  expandCSV(f.actors),
		Notify:  f.notify,
	}
	edit := func(l *manifest.Link) error {
		if l.Events == nil {
			l.Events = &manifest.LinkEvents{}
		}
		l.Events.Enabled = true
		l.Events.BatchWindowSeconds = f.window
		l.Events.MaxEventsPerMail = f.maxPer
		l.Events.Subscriptions = append(l.Events.Subscriptions, sub)
		return nil
	}
	if err := mutateLink(f.stateDir, f.linkName, edit); err != nil {
		say(io.Discard, "link events add: %v", err)
		osExit2()
		return
	}
	say(io.Discard, "events: added subscription to %s on link %s (schema_version=3)", f.to, f.linkName)
}

func cmdLinkEventsList(_ctx context.Context, args []string) {
	fs := flag.NewFlagSet("link events list", flag.ExitOnError)
	f := linkEventsFlags{}
	newLinkEventsFlags(fs, &f)
	_ = fs.Parse(args)
	if f.linkName == "" {
		say(io.Discard, "link events list: --link is required")
		osExit2()
		return
	}
	mf, err := manifest.Load(manifestPath(f.stateDir))
	if err != nil {
		say(io.Discard, "link events list: %v", err)
		osExit2()
		return
	}
	l, ok := findLink(mf, f.linkName)
	if !ok {
		say(io.Discard, "link events list: unknown link %q", f.linkName)
		osExit2()
		return
	}
	if l.Events == nil || !l.Events.Enabled {
		fmt.Println("events: disabled")
		return
	}
	fmt.Printf("events: enabled, batch_window=%ds, max_per_mail=%d\n",
		l.Events.BatchWindowSecondsEffective(), l.Events.MaxEventsPerMailEffective())
	for i, s := range l.Events.Subscriptions {
		line := fmt.Sprintf("[%d] to=%s", i, strings.Join(s.To, ","))
		if len(s.Sources) > 0 {
			line += " sources=" + strings.Join(s.Sources, ",")
		}
		if len(s.Kinds) > 0 {
			line += " kinds=" + strings.Join(s.Kinds, ",")
		}
		if len(s.Actors) > 0 {
			line += " actors=" + strings.Join(s.Actors, ",")
		}
		if s.Notify != "" {
			line += " notify=" + s.Notify
		}
		fmt.Println(line)
	}
}

func cmdLinkEventsRemove(_ctx context.Context, args []string) {
	fs := flag.NewFlagSet("link events remove", flag.ExitOnError)
	f := linkEventsFlags{}
	newLinkEventsFlags(fs, &f)
	_ = fs.Parse(args)
	if f.linkName == "" {
		say(io.Discard, "link events remove: --link is required")
		osExit2()
		return
	}
	seat := ""
	if len(f.to) > 0 {
		seat = f.to[0]
	}
	if seat == "" {
		say(io.Discard, "link events remove: --to <seat> is required (drops the seat from every subscription)")
		osExit2()
		return
	}
	edit := func(l *manifest.Link) error {
		if l.Events == nil {
			return nil
		}
		next := l.Events.Subscriptions[:0]
		for _, s := range l.Events.Subscriptions {
			kept := s.To[:0]
			for _, h := range s.To {
				if h != seat {
					kept = append(kept, h)
				}
			}
			if len(kept) == 0 {
				continue
			}
			s.To = kept
			next = append(next, s)
		}
		l.Events.Subscriptions = next
		if len(next) == 0 {
			l.Events.Enabled = false
		}
		return nil
	}
	if err := mutateLink(f.stateDir, f.linkName, edit); err != nil {
		say(io.Discard, "link events remove: %v", err)
		osExit2()
		return
	}
	say(io.Discard, "events: removed %s from link %s (zero recipients disables the block)", seat, f.linkName)
}

func cmdLinkEventsOff(_ctx context.Context, args []string) {
	fs := flag.NewFlagSet("link events off", flag.ExitOnError)
	f := linkEventsFlags{}
	newLinkEventsFlags(fs, &f)
	_ = fs.Parse(args)
	if f.linkName == "" {
		say(io.Discard, "link events off: --link is required")
		osExit2()
		return
	}
	edit := func(l *manifest.Link) error {
		if l.Events != nil {
			l.Events.Enabled = false
			l.Events.Subscriptions = nil
		}
		return nil
	}
	if err := mutateLink(f.stateDir, f.linkName, edit); err != nil {
		say(io.Discard, "link events off: %v", err)
		osExit2()
		return
	}
	say(io.Discard, "events: link %s disabled; next tick() closes the sink", f.linkName)
}

// findLink looks up a link by name.
func findLink(mf manifest.File, name string) (manifest.Link, bool) {
	for _, l := range mf.Links {
		if l.Name == name {
			return l, true
		}
	}
	return manifest.Link{}, false
}

// mutateLink applies an edit to the named link in the manifest and saves
// with the schema_version bump to 3 when an events block is written. The
// edit runs under no process-wide lock — concurrent edits to the same
// manifest are not supported by this CLI (same contract as link share add).
func mutateLink(stateDir, name string, edit func(*manifest.Link) error) error {
	path := manifestPath(stateDir)
	mf, err := manifest.Load(path)
	if err != nil {
		return err
	}
	found := false
	hasEvents := false
	for i := range mf.Links {
		if mf.Links[i].Name != name {
			if mf.Links[i].Events != nil {
				hasEvents = true
			}
			continue
		}
		if err := edit(&mf.Links[i]); err != nil {
			return err
		}
		if mf.Links[i].Events != nil {
			hasEvents = true
		}
		found = true
	}
	if !found {
		return errors.New("unknown link: " + name)
	}
	// If any events block is now set, the file's schema must be 3 (an
	// older amq-remote refuses to read the file, which is the contract).
	if hasEvents && mf.SchemaVersion != manifest.LinkEventsConfigVersion {
		mf.SchemaVersion = manifest.LinkEventsConfigVersion
	}
	if err := manifest.Validate(mf); err != nil {
		return err
	}
	return manifest.Write(path, mf)
}

// expandCSV flattens repeatable CSV flags into one deduped list.
func expandCSV(flags []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, f := range flags {
		for _, v := range strings.Split(f, ",") {
			v = strings.TrimSpace(v)
			if v == "" {
				continue
			}
			if seen[v] {
				continue
			}
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

// multiStringFlag is a flag.Value that collects repeatable string flags.
type multiStringFlag []string

func (m *multiStringFlag) String() string { return strings.Join(*m, ",") }
func (m *multiStringFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

// manifestPath resolves the endpoint's manifest file path.
func manifestPath(stateDir string) string { return manifest.DefaultPath(stateDir) }

// osExit2 matches the main.go convention: print and exit 2 for usage errors.
var osExit2 = func() { os.Exit(2) }

// defaultRoot and defaultStateDir match existing CLI defaults: $HOME amq/
// layout, mirroring main.go's flag-registration. Both fall back to TMPDIR
// when no HOME is available, so CLI commands never silently write under a
// path the user did not pick.
func defaultRoot() string {
	if v := os.Getenv("AMQ_ROOT"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = os.TempDir()
	}
	return home + string(os.PathSeparator) + ".agent-message-queue"
}

func defaultStateDir() string {
	if v := os.Getenv("AMQ_REMOTE_STATE"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = os.TempDir()
	}
	return home + string(os.PathSeparator) + ".agent-message-queue" + string(os.PathSeparator) + "remote"
}
