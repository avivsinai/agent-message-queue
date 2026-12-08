// Live-reload helpers + `amq-remote link events …` subcommands.
//
// eventsSignature is a content fingerprint of a link's events block. sync()
// compares it with the running link's eventsSig so a manifest edit tears
// the old sink down and builds a fresh one (one active sink per link).
//
// The CLI goes through the same `addCommon` / `c.stateDir()` / `finish()` flow
// as every other `link` subcommand, so --root, AM_ROOT and binding.MachineRoot()
// are honored and --json output stays consistent.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/remote/linkio"
	"github.com/avivsinai/agent-message-queue/internal/remote/manifest"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
)

// eventsSignature is a stable fingerprint of a link's events block. The
// empty string means "no subscription" — a sync() against that signature
// is a no-op when the running link also has none.
func eventsSignature(l manifest.Link) string {
	if l.Events == nil || !l.Events.Enabled {
		return ""
	}
	data, _ := json.Marshal(l.Events)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}

// buildEventsSink constructs the linkio.EventsSink for a link whose events
// block is enabled, or returns nil. The sink's delivery closure fans each
// batch out as one untrusted mail per matching seat.
func (ls *linkSet) buildEventsSink(name string, l manifest.Link) *linkio.EventsSink {
	if l.Events == nil || !l.Events.Enabled || len(l.Events.Subscriptions) == 0 {
		return nil
	}
	mailSink := &EventsMailSink{
		Root: ls.root,
		From: "link-events",
	}
	sink, err := linkio.NewEventsSink(ls.stateDir, linkio.EventsSinkConfig{
		LinkName: name,
		Sources:  unionEventFields(l.Events, func(s manifest.EventSubscription) []string { return s.Sources }),
		Kinds:    unionEventFields(l.Events, func(s manifest.EventSubscription) []string { return s.Kinds }),
		Actors:   unionEventFields(l.Events, func(s manifest.EventSubscription) []string { return s.Actors }),
		Delivery: mailSink.NewEventsDelivery(name, l.Events.Subscriptions),
		Logf:     func(f string, a ...any) { say(ls.stderr, f, a...) },
	})
	if err != nil {
		say(ls.stderr, "events sink %s: %v", name, err)
		return nil
	}
	return sink
}

// unionEventFields combines a per-subscription filter field into the
// server-side widening. nil means unfiltered (universal set). If any
// subscription leaves a dimension unrestricted, the union for that dimension
// is also unrestricted — otherwise the server would drop events the
// unrestricted seat is supposed to see.
func unionEventFields(e *manifest.LinkEvents, pick func(manifest.EventSubscription) []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range e.Subscriptions {
		values := pick(s)
		if len(values) == 0 {
			// Unfiltered seat ⇒ unfiltered union; server must not narrow.
			return nil
		}
		for _, v := range values {
			k := strings.ToLower(v)
			if seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, v)
		}
	}
	// All subs had a non-empty filter ⇒ collected union narrows.
	return out
}

// linkEvents is the `link events` entry point, dispatched via the standard
// `link()` switch.
func linkEvents(args []string, stdout, stderr io.Writer, probe *jsonProbe) (any, int, error) {
	if len(args) == 0 {
		return nil, protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "usage: amq-remote link events {add,list,remove,off} [flags]")
	}
	switch args[0] {
	case "add":
		return linkEventsAdd(args[1:], stdout, stderr, probe)
	case "list":
		return linkEventsList(args[1:], stdout, probe)
	case "remove":
		return linkEventsRemove(args[1:], stdout, stderr, probe)
	case "off":
		return linkEventsOff(args[1:], stdout, stderr, probe)
	default:
		return nil, protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "unknown events subcommand %q", args[0])
	}
}

// linkEventsOptions holds the per-subscription filter values CLI flags bind
// into, plus the link selector.
type linkEventsOptions struct {
	c        *common
	link     string
	to       multiStringFlag
	sources  multiStringFlag
	kinds    multiStringFlag
	actors   multiStringFlag
	notify   string
	seatList bool
}

// commonLinkEventsFlags registers the flags every events subcommand shares.
func commonLinkEventsFlags(fs *flag.FlagSet, o *linkEventsOptions, probe *jsonProbe) {
	// The common flag set already includes --root (and the state-dir resolve).
	o.c = addCommon(fs, probe)
	fs.StringVar(&o.link, "link", "", "manifest link name (required)")
}

func linkEventsAdd(args []string, stdout, stderr io.Writer, probe *jsonProbe) (any, int, error) {
	fs := flag.NewFlagSet("link events add", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var o linkEventsOptions
	commonLinkEventsFlags(fs, &o, probe)
	fs.Var(&o.to, "to", "add: recipient seat address (handle, handle@session, handle@project@session; repeatable)")
	fs.Var(&o.sources, "sources", "add: sources filter (repeatable, CSV)")
	fs.Var(&o.kinds, "kinds", "add: event-kind filter (repeatable, CSV)")
	fs.Var(&o.actors, "actors", "add: actor allow-list (repeatable, CSV)")
	fs.StringVar(&o.notify, "notify", manifest.EventNotifyWake, "add: wake or passive")
	if err := fs.Parse(args); err != nil {
		return nil, protocol.ExitUsage, err
	}
	if o.link == "" {
		return nil, protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "link events add: --link is required")
	}
	if len(o.to) == 0 {
		return nil, protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "link events add: --to <seat> is required (repeatable)")
	}
	for _, h := range o.to {
		if !manifest.ValidEventRecipient(h) {
			return nil, protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "link events add: invalid recipient %q (want handle[@session[@project]])", h)
		}
	}
	stateDir, err := o.c.stateDir()
	if err != nil {
		return nil, protocol.ExitError, err
	}
	sub := manifest.EventSubscription{
		To:      []string(o.to),
		Sources: expandCSV(o.sources),
		Kinds:   expandCSV(o.kinds),
		Actors:  expandCSV(o.actors),
		Notify:  o.notify,
	}
	edit := func(l *manifest.Link) error {
		if l.Events == nil {
			l.Events = &manifest.LinkEvents{}
		}
		l.Events.Enabled = true
		l.Events.Subscriptions = append(l.Events.Subscriptions, sub)
		return nil
	}
	if err := mutateLinkManifest(stateDir, o.link, edit); err != nil {
		return nil, protocol.ExitError, err
	}
	result := map[string]any{"link": o.link, "added": sub}
	// Write an operator-readable note unless --json was requested; the
	// dispatch's finish() emits the JSON when needed.
	if !probe.wantJSON(args) && stdout != nil {
		_, _ = fmt.Fprintf(stdout, "events: added recipients %v on link %s (schema_version=%d)\n", o.to, o.link, manifest.LinkEventsConfigVersion)
	}
	return result, protocol.ExitSuccess, nil
}

func linkEventsList(args []string, stdout io.Writer, probe *jsonProbe) (any, int, error) {
	fs := flag.NewFlagSet("link events list", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var o linkEventsOptions
	commonLinkEventsFlags(fs, &o, probe)
	fs.BoolVar(&o.seatList, "json", false, "JSON output")
	if err := fs.Parse(args); err != nil {
		return nil, protocol.ExitUsage, err
	}
	if o.link == "" {
		return nil, protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "link events list: --link is required")
	}
	stateDir, err := o.c.stateDir()
	if err != nil {
		return nil, protocol.ExitError, err
	}
	mf, err := manifest.Load(manifest.DefaultPath(stateDir))
	if err != nil {
		return nil, protocol.ExitError, err
	}
	l, ok := findLink(mf, o.link)
	if !ok {
		return nil, protocol.ExitError, protocol.Refuse(protocol.CodeInvalid, "unknown link %q", o.link)
	}
	if o.seatList {
		return map[string]any{"link": o.link, "events": l.Events}, protocol.ExitSuccess, nil
	}
	if probe.wantJSON(args) {
		return l.Events, protocol.ExitSuccess, nil
	}
	if l.Events == nil || !l.Events.Enabled {
		_, _ = fmt.Fprintln(stdout, "events: disabled")
		return map[string]any{"link": o.link, "enabled": false}, protocol.ExitSuccess, nil
	}
	_, _ = fmt.Fprintln(stdout, "events: enabled")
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
		_, _ = fmt.Fprintln(stdout, line)
	}
	return l.Events, protocol.ExitSuccess, nil
}

func linkEventsRemove(args []string, stdout, stderr io.Writer, probe *jsonProbe) (any, int, error) {
	fs := flag.NewFlagSet("link events remove", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var o linkEventsOptions
	commonLinkEventsFlags(fs, &o, probe)
	fs.Var(&o.to, "to", "seat to drop from every subscription")
	if err := fs.Parse(args); err != nil {
		return nil, protocol.ExitUsage, err
	}
	if o.link == "" {
		return nil, protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "link events remove: --link is required")
	}
	if len(o.to) == 0 {
		return nil, protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "link events remove: --to <seat> is required")
	}
	seat := o.to[0]
	stateDir, err := o.c.stateDir()
	if err != nil {
		return nil, protocol.ExitError, err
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
	if err := mutateLinkManifest(stateDir, o.link, edit); err != nil {
		return nil, protocol.ExitError, err
	}
	_, _ = fmt.Fprintf(stdout, "events: removed %s from link %s (zero recipients disables the block)\n", seat, o.link)
	return map[string]any{"link": o.link, "removed": seat}, protocol.ExitSuccess, nil
}

func linkEventsOff(args []string, stdout, stderr io.Writer, probe *jsonProbe) (any, int, error) {
	fs := flag.NewFlagSet("link events off", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var o linkEventsOptions
	commonLinkEventsFlags(fs, &o, probe)
	if err := fs.Parse(args); err != nil {
		return nil, protocol.ExitUsage, err
	}
	if o.link == "" {
		return nil, protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "link events off: --link is required")
	}
	stateDir, err := o.c.stateDir()
	if err != nil {
		return nil, protocol.ExitError, err
	}
	edit := func(l *manifest.Link) error {
		if l.Events != nil {
			l.Events.Enabled = false
			l.Events.Subscriptions = nil
		}
		return nil
	}
	if err := mutateLinkManifest(stateDir, o.link, edit); err != nil {
		return nil, protocol.ExitError, err
	}
	_, _ = fmt.Fprintf(stdout, "events: link %s disabled; the running endpoint drops the sink on the next tick\n", o.link)
	return map[string]any{"link": o.link, "enabled": false}, protocol.ExitSuccess, nil
}

// findLink returns the link with the given name.
func findLink(mf manifest.File, name string) (manifest.Link, bool) {
	for _, l := range mf.Links {
		if l.Name == name {
			return l, true
		}
	}
	return manifest.Link{}, false
}

// mutateLinkManifest applies an edit to the named link in the manifest file
// and writes the file back. schema_version is bumped to 3 whenever any
// events block is present, so an older amq-remote fails loudly instead of
// silently ignoring the events config.
func mutateLinkManifest(stateDir, name string, edit func(*manifest.Link) error) error {
	path := manifest.DefaultPath(stateDir)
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
		return protocol.Refuse(protocol.CodeInvalid, "unknown link: %s", name)
	}
	if hasEvents && mf.SchemaVersion != manifest.LinkEventsConfigVersion {
		mf.SchemaVersion = manifest.LinkEventsConfigVersion
	}
	if err := manifest.Validate(mf); err != nil {
		return err
	}
	return manifest.Write(path, mf)
}

// multiStringFlag collects repeatable string flags.
type multiStringFlag []string

func (m *multiStringFlag) String() string { return strings.Join(*m, ",") }
func (m *multiStringFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

// expandCSV flattens repeatable CSV flags into a sorted deduped list.
func expandCSV(flags []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, f := range flags {
		for _, v := range strings.Split(f, ",") {
			v = strings.TrimSpace(v)
			if v == "" || seen[v] {
				continue
			}
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}
