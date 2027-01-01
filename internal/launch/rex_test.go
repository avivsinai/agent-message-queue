package launch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// fakeRex models one Rex server behind the run seam: whoami, the inventory
// script, and the guarded script with the methods the backend calls.
type fakeRexPane struct {
	ID          string
	Label       string
	Creator     string
	Command     []string
	Cwd         string
	Interactive bool
	KeptOnExit  bool
	// Exit is the exit code of a program that exited in a kept pane; nil while
	// it runs. PID is the pane's child process while it runs.
	Exit *int
	PID  int
	// Foreground is the argv0 of the pane's foreground process, with its pid,
	// and Ancestors the pids between it and the child. A login shell at its
	// prompt has an argv0 starting with "-" and the child as its one ancestor.
	Foreground string
	FgPID      int
	Ancestors  []int
}

// idle is the replace and process scripts' idle_login_shell rule.
func (p fakeRexPane) idle() bool {
	return p.Exit == nil && p.PID > 0 && strings.HasPrefix(p.Foreground, "-") && slices.Equal(p.Ancestors, []int{p.PID})
}

// pids are the processes the pane reports: its child, foreground, ancestors.
func (p fakeRexPane) pids() []int {
	if p.Exit != nil {
		return []int{}
	}
	pids := []int{p.PID}
	if p.FgPID > 0 {
		pids = append(pids, p.FgPID)
	}
	return append(pids, p.Ancestors...)
}

// restart stops the server: every program ends, ids, labels and layout stay,
// and each pane comes back as a login shell at its prompt on a new generation.
// The host id stays unless host names another server's.
func (f *fakeRex) restart(instance, host string) {
	f.instance = instance
	if host != "" {
		f.host = host
	}
	recorded, parent := os.Getpid(), os.Getppid()
	restore := func(p *fakeRexPane) {
		for {
			f.seq++
			login, shell := 80000+2*f.seq, 80001+2*f.seq
			// A fake pane PID must not collide with the test process or its
			// parent: recovery records those real processes as exec holders.
			if login == recorded || shell == recorded || login == parent || shell == parent {
				continue
			}
			p.Exit, p.PID, p.Foreground, p.FgPID, p.Ancestors = nil, login, "-zsh", shell, []int{login}
			break
		}
	}
	for _, s := range f.sessions {
		for _, w := range s.Windows {
			for i := range w.Panes {
				restore(&w.Panes[i])
			}
		}
		for i := range s.Detached {
			restore(&s.Detached[i])
		}
	}
}

// exitShell ends the login shell of a restored pane, as "exit" at its prompt
// does: Rex keeps the pane and reports last_exit = {exit_code = 0} and no
// child or foreground (facts file, "A restored pane after its shell exits",
// measured after a real restart).
func (f *fakeRex) exitShell(p *fakeRexPane) {
	code := 0
	p.Exit, p.PID, p.Foreground, p.FgPID, p.Ancestors = &code, 0, "", 0, nil
}

// busy starts a program at the prompt of a login-shell pane: the program
// becomes the foreground and the shell an ancestor.
func (f *fakeRex) busy(p *fakeRexPane) {
	f.seq++
	p.Foreground, p.Ancestors, p.FgPID = "sleep", []int{p.FgPID, p.PID}, 90000+f.seq
}

type fakeRexWindow struct {
	ID         string
	Label      string
	Panes      []fakeRexPane
	Directions []string
	Ratios     []float64
}

type fakeRexSession struct {
	ID      string
	Windows []*fakeRexWindow
	// Detached panes are in no tab and still run.
	Detached []fakeRexPane
}

type fakeRex struct {
	t        *testing.T
	instance string
	outside  bool
	sessions []*fakeRexSession
	// calls lists "whoami", "inventory", or "guarded <method>" in order.
	calls        []string
	seq          int
	whoamiErr    error
	inventoryErr error
	// onGuarded and onInventory run before the nth call of that kind, from 1.
	onGuarded   func(n int)
	onInventory func(n int)
	guardedN    int
	inventoryN  int
	// repeat lists the first "window" or "block" of the inventory twice.
	repeat string
	// noSessionList answers as the inventory script does when session.list
	// comes back without its sessions member.
	noSessionList bool
	// lostReply performs the named method, then fails the call as a lost reply.
	// "replace" names the whole pane replacement script.
	lostReply string
	focused   string
	// host is the server's host id, which server.status reports.
	host string
	// onProcess runs before the process script reads a pane.
	onProcess func(block string)
	// replaceErr fails the replacement script before it reaches the server.
	replaceErr error
	// onReplace runs when the replacement script reaches the server.
	onReplace func()
	// closeRefused makes the server refuse block.close in the replacement.
	closeRefused bool
	// processErr fails the process method of the process script.
	processErr string
}

type fakeRexLayoutNode struct {
	Block *struct {
		Flavor  string
		Label   string
		Options struct {
			Command     []string
			Cwd         string
			Interactive bool
			Exit        *struct {
				OnCompletion *bool `json:"on_completion"`
			}
		}
	}
	Split *struct {
		Direction string
		Ratio     float64
		Before    fakeRexLayoutNode
		After     fakeRexLayoutNode
	}
}

func (f *fakeRex) nextID(kind string) string {
	f.seq++
	return fmt.Sprintf("%s:019c5a10-75d8-7eef-8db7-%012x", kind, f.seq)
}

func (f *fakeRex) emit(value any) (string, error) {
	raw, err := json.Marshal(value)
	return string(raw), err
}

func (f *fakeRex) run(_ context.Context, stdin string, args ...string) (string, error) {
	f.t.Helper()
	if slices.Contains(args, "--autostart=false") {
		f.t.Fatalf("run seam must receive command args without runner flags: %v", args)
	}
	if reflect.DeepEqual(args, []string{"whoami", "--json"}) && stdin == "" {
		f.calls = append(f.calls, "whoami")
		if f.whoamiErr != nil {
			return "", f.whoamiErr
		}
		value := map[string]any{"instance_id": f.instance, "api_revision": 24, "rex_version": "0.1.0-preview.25"}
		if !f.outside {
			first := f.sessions[0].Windows[0]
			value["session_id"], value["window_id"], value["block_id"] = f.sessions[0].ID, first.ID, first.Panes[0].ID
		}
		return f.emit(value)
	}
	if len(args) != 6 || args[0] != "do" || args[1] != "-e" || args[3] != "--args" || args[4] != "-" || args[5] != "--json" {
		f.t.Fatalf("unknown rex call: %v", args)
	}
	switch args[2] {
	case rexInventoryScript:
		f.calls = append(f.calls, "inventory")
		f.inventoryN++
		if f.onInventory != nil {
			f.onInventory(f.inventoryN)
		}
		if f.inventoryErr != nil {
			return "", f.inventoryErr
		}
		if f.noSessionList {
			return f.emit(map[string]any{"error": "session.list: the answer has no sessions list"})
		}
		return f.emit(map[string]any{"instance_id": f.instance, "host_id": f.host, "api_revision": 24, "sessions": f.reads()})
	case rexGuardedScript:
		return f.guarded(stdin)
	case rexProcessScript:
		return f.processes(stdin)
	case rexReplaceScript:
		return f.replace(stdin)
	case rexReplaceAbsentScript:
		return f.replaceAbsent(stdin)
	case rexRemoveScript:
		return f.removeVacant(stdin)
	}
	f.t.Fatalf("unknown rex script: %q", args[2])
	return "", nil
}

// reads is what the inventory script returns per session: its view, and its
// block list with the detached panes.
func (f *fakeRex) reads() []any {
	block := func(p fakeRexPane) any {
		return map[string]any{"block_id": p.ID, "label": p.Label, "creator_name": p.Creator, "flavor": p.Creator + ".shell"}
	}
	reads := make([]any, 0, len(f.sessions))
	for si, s := range f.sessions {
		windows := make([]any, 0, len(s.Windows))
		listed := []any{}
		for wi, w := range s.Windows {
			blocks := make([]any, 0, len(w.Panes))
			for pi, p := range w.Panes {
				blocks = append(blocks, block(p))
				listed = append(listed, block(p))
				if f.repeat == "block" && si == 0 && wi == 0 && pi == 0 {
					blocks = append(blocks, block(p))
				}
			}
			window := map[string]any{"window_id": w.ID, "label": w.Label, "layers": []any{map[string]any{"kind": "tiled", "blocks": blocks}}}
			windows = append(windows, window)
			if f.repeat == "window" && si == 0 && wi == 0 {
				windows = append(windows, map[string]any{"window_id": w.ID, "label": w.Label, "layers": []any{}})
			}
		}
		for _, p := range s.Detached {
			listed = append(listed, block(p))
		}
		reads = append(reads, map[string]any{"blocks": listed,
			"view": map[string]any{"session_id": s.ID, "label": "existing", "revision": 1, "windows": windows}})
	}
	return reads
}

func (f *fakeRex) guarded(stdin string) (string, error) {
	f.t.Helper()
	var call struct {
		Instance string          `json:"instance"`
		Session  string          `json:"session"`
		Method   string          `json:"method"`
		Params   json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal([]byte(stdin), &call); err != nil {
		f.t.Fatalf("guarded args %q: %v", stdin, err)
	}
	f.calls = append(f.calls, "guarded "+call.Method)
	f.guardedN++
	if f.onGuarded != nil {
		f.onGuarded(f.guardedN)
	}
	if call.Instance != f.instance {
		return f.emit(map[string]any{"instance_id": f.instance, "refused": "generation"})
	}
	var session *fakeRexSession
	for _, s := range f.sessions {
		if s.ID == call.Session {
			session = s
		}
	}
	if session == nil {
		return f.emit(map[string]any{"instance_id": f.instance, "error": "session.attach: session not found (status=404 code=not_found)"})
	}
	var params struct {
		SessionID   string            `json:"session_id"`
		BlockID     string            `json:"block_id"`
		WindowLabel string            `json:"window_label"`
		Focus       *bool             `json:"focus"`
		Layout      fakeRexLayoutNode `json:"layout"`
	}
	if err := json.Unmarshal(call.Params, &params); err != nil || params.SessionID != call.Session {
		f.t.Fatalf("%s params %s: %v", call.Method, call.Params, err)
	}
	var result any
	switch call.Method {
	case "session.new_window":
		if params.Focus == nil || *params.Focus {
			f.t.Fatalf("session.new_window must not focus the new tab: %s", call.Params)
		}
		window := &fakeRexWindow{ID: f.nextID("window"), Label: params.WindowLabel}
		f.addLayout(window, params.Layout)
		session.Windows = append(session.Windows, window)
		ids := make([]string, 0, len(window.Panes))
		for _, p := range window.Panes {
			ids = append(ids, p.ID)
		}
		result = map[string]any{"window_id": window.ID, "block_ids": ids, "revision": 2}
	case "session.new_split":
		var split struct {
			AnchorID string `json:"anchor_id"`
		}
		if err := json.Unmarshal(call.Params, &split); err != nil || params.Focus == nil || *params.Focus {
			f.t.Fatalf("session.new_split must not focus the new panes: %s, %v", call.Params, err)
		}
		at := slices.IndexFunc(session.Windows, func(w *fakeRexWindow) bool {
			return slices.ContainsFunc(w.Panes, func(p fakeRexPane) bool { return p.ID == split.AnchorID })
		})
		if at < 0 {
			return f.emit(map[string]any{"instance_id": f.instance, "error": "session.new_split: block not found (status=404 code=not_found)"})
		}
		tab, opened := session.Windows[at], []string{}
		before := len(tab.Panes)
		f.addLayout(tab, params.Layout)
		for _, pane := range tab.Panes[before:] {
			opened = append(opened, pane.ID)
		}
		result = map[string]any{"anchor_id": split.AnchorID, "block_ids": opened, "revision": 3}
	case "block.close":
		if !f.removePane(session, params.BlockID) {
			return f.emit(map[string]any{"instance_id": f.instance, "error": fmt.Sprintf(`block.close: stream response "control-6" failed: block not found: %s (status=404 code=not_found)`, params.BlockID)})
		}
		result = map[string]any{}
	case "session.focus_block":
		f.focused = params.BlockID
		result = map[string]any{}
	default:
		f.t.Fatalf("unknown guarded method %q", call.Method)
	}
	if call.Method == f.lostReply {
		return "", errors.New("rex do: signal: killed")
	}
	return f.emit(map[string]any{"instance_id": f.instance, "result": result})
}

// pane finds a pane of session in a tab or detached.
func (f *fakeRex) pane(session *fakeRexSession, id string) *fakeRexPane {
	for _, w := range session.Windows {
		for i := range w.Panes {
			if w.Panes[i].ID == id {
				return &w.Panes[i]
			}
		}
	}
	for i := range session.Detached {
		if session.Detached[i].ID == id {
			return &session.Detached[i]
		}
	}
	return nil
}

func (f *fakeRex) session(id string) *fakeRexSession {
	for _, s := range f.sessions {
		if s.ID == id {
			return s
		}
	}
	return nil
}

// processes answers the process script: a running pane reports its child, a
// pane whose program exited reports last_exit and no child.
func (f *fakeRex) processes(stdin string) (string, error) {
	f.t.Helper()
	var args struct {
		Session string   `json:"session"`
		Blocks  []string `json:"blocks"`
	}
	if err := json.Unmarshal([]byte(stdin), &args); err != nil {
		f.t.Fatalf("process args %q: %v", stdin, err)
	}
	f.calls = append(f.calls, "processes")
	session := f.session(args.Session)
	if session == nil {
		return f.emit(map[string]any{"instance_id": f.instance, "error": "session.attach: session not found (status=404 code=not_found)"})
	}
	panes := []any{}
	for _, id := range args.Blocks {
		if f.onProcess != nil {
			f.onProcess(id)
		}
		if f.processErr != "" {
			return f.emit(map[string]any{"instance_id": f.instance, "error": "com.superlogical.terminal.process: " + f.processErr})
		}
		p := f.pane(session, id)
		if p == nil {
			return f.emit(map[string]any{"instance_id": f.instance, "error": "com.superlogical.terminal.process: block not found (status=404 code=not_found)"})
		}
		row := map[string]any{"block_id": id, "exited": p.Exit != nil, "idle": p.idle(), "pids": p.pids()}
		if p.Exit == nil {
			row["child_pid"] = p.PID
		}
		panes = append(panes, row)
	}
	return f.emit(map[string]any{"instance_id": f.instance, "panes": panes})
}

// holds is the tab check of the seat scripts: want and nothing else, or with
// shared, want beside any other panes.
func (w *fakeRexWindow) holds(want []string, shared bool) bool {
	var ids []string
	for _, p := range w.Panes {
		if shared && !slices.Contains(want, p.ID) {
			continue
		}
		if p.Creator != rexTerminalCreator {
			return false
		}
		ids = append(ids, p.ID)
	}
	return sameStringSet(ids, want)
}

// replace answers the replacement script. session.new_split puts the new pane
// before its anchor under a new split, and block.close of the anchor removes
// it and that split, so the new pane takes the old one's place and the tab
// keeps its other splits.
func (f *fakeRex) replace(stdin string) (string, error) {
	f.t.Helper()
	f.calls = append(f.calls, "replace")
	if f.replaceErr != nil {
		return "", f.replaceErr
	}
	if f.onReplace != nil {
		f.onReplace()
	}
	var args struct {
		Instance string   `json:"instance"`
		Session  string   `json:"session"`
		Window   string   `json:"window"`
		Shared   bool     `json:"shared"`
		Blocks   []string `json:"blocks"`
		Creator  string   `json:"creator"`
		Old      string   `json:"old"`
		Restored bool     `json:"restored"`
		Split    struct {
			SessionID string            `json:"session_id"`
			AnchorID  string            `json:"anchor_id"`
			Direction string            `json:"direction"`
			Side      string            `json:"side"`
			Ratio     float64           `json:"ratio"`
			Focus     *bool             `json:"focus"`
			Layout    fakeRexLayoutNode `json:"layout"`
		} `json:"split"`
	}
	if err := json.Unmarshal([]byte(stdin), &args); err != nil {
		f.t.Fatalf("replace args %q: %v", stdin, err)
	}
	if args.Split.SessionID != args.Session || args.Split.AnchorID != args.Old || args.Split.Side != "before" || args.Split.Focus == nil || *args.Split.Focus || args.Creator != rexTerminalCreator {
		f.t.Fatalf("replacement split = %s", stdin)
	}
	if args.Instance != f.instance {
		return f.emit(map[string]any{"instance_id": f.instance, "refused": "generation"})
	}
	session := f.session(args.Session)
	if session == nil {
		return f.emit(map[string]any{"instance_id": f.instance, "error": "session.attach: session not found (status=404 code=not_found)"})
	}
	var tab *fakeRexWindow
	for _, w := range session.Windows {
		if w.ID == args.Window {
			tab = w
		}
	}
	if tab == nil {
		return f.emit(map[string]any{"instance_id": f.instance, "refused": "inventory"})
	}
	if !tab.holds(args.Blocks, args.Shared) {
		return f.emit(map[string]any{"instance_id": f.instance, "refused": "inventory"})
	}
	old := slices.IndexFunc(tab.Panes, func(p fakeRexPane) bool { return p.ID == args.Old })
	if old < 0 {
		return f.emit(map[string]any{"instance_id": f.instance, "error": "com.superlogical.terminal.process: block not found (status=404 code=not_found)"})
	}
	if args.Restored && !tab.Panes[old].idle() && tab.Panes[old].Exit == nil || !args.Restored && tab.Panes[old].Exit == nil {
		return f.emit(map[string]any{"instance_id": f.instance, "refused": "running"})
	}
	staged := &fakeRexWindow{}
	f.addLayout(staged, args.Split.Layout)
	if len(staged.Panes) != 1 {
		f.t.Fatalf("replacement layout = %#v", args.Split.Layout)
	}
	fresh := staged.Panes[0]
	tab.Panes = slices.Insert(tab.Panes, old, fresh)
	tab.Directions, tab.Ratios = append(tab.Directions, args.Split.Direction), append(tab.Ratios, args.Split.Ratio)
	named := []string{fresh.ID}
	split := map[string]any{"anchor_id": args.Old, "block_ids": named, "split_ids": []string{f.nextID("split")}, "revision": 3}
	// The script closes the old pane only for one well-formed, unbound new id.
	if len(named) != 1 {
		return f.emit(map[string]any{"instance_id": f.instance, "split": split, "error": "session.new_split: the answer does not name exactly one pane"})
	}
	if _, err := parseRexID(named[0], "block"); err != nil {
		return f.emit(map[string]any{"instance_id": f.instance, "split": split, "error": "session.new_split: the answer does not name a pane id"})
	}
	if f.closeRefused {
		return f.emit(map[string]any{"instance_id": f.instance, "split": split,
			"error": `block.close: stream response "control-7" failed: block is busy (status=409 code=conflict)`})
	}
	tab.Panes = slices.Delete(tab.Panes, old+1, old+2)
	tab.Directions, tab.Ratios = tab.Directions[:len(tab.Directions)-1], tab.Ratios[:len(tab.Ratios)-1]
	if f.lostReply == "replace" {
		return "", errors.New("rex do: signal: killed")
	}
	return f.emit(map[string]any{"instance_id": f.instance, "result": split})
}

func (f *fakeRex) replaceAbsent(stdin string) (string, error) {
	f.t.Helper()
	f.calls = append(f.calls, "replace_absent")
	if f.replaceErr != nil {
		return "", f.replaceErr
	}
	if f.onReplace != nil {
		f.onReplace()
	}
	var args struct {
		Instance string   `json:"instance"`
		Session  string   `json:"session"`
		Window   string   `json:"window"`
		Shared   bool     `json:"shared"`
		Siblings []string `json:"siblings"`
		Creator  string   `json:"creator"`
		Old      string   `json:"old"`
		Split    struct {
			SessionID string            `json:"session_id"`
			AnchorID  string            `json:"anchor_id"`
			Direction string            `json:"direction"`
			Side      string            `json:"side"`
			Ratio     float64           `json:"ratio"`
			Focus     *bool             `json:"focus"`
			Layout    fakeRexLayoutNode `json:"layout"`
		} `json:"split"`
	}
	if err := json.Unmarshal([]byte(stdin), &args); err != nil {
		f.t.Fatalf("replace_absent args %q: %v", stdin, err)
	}
	if args.Split.SessionID != args.Session || args.Split.Focus == nil || *args.Split.Focus || args.Creator != rexTerminalCreator {
		f.t.Fatalf("replace_absent split = %s", stdin)
	}
	if args.Instance != f.instance {
		return f.emit(map[string]any{"instance_id": f.instance, "refused": "generation"})
	}
	for _, s := range f.sessions {
		if f.pane(s, args.Old) != nil {
			return f.emit(map[string]any{"instance_id": f.instance, "refused": "old_present"})
		}
	}
	session := f.session(args.Session)
	if session == nil {
		return f.emit(map[string]any{"instance_id": f.instance, "error": "session.attach: session not found (status=404 code=not_found)"})
	}
	var tab *fakeRexWindow
	for _, w := range session.Windows {
		if w.ID == args.Window {
			tab = w
		}
	}
	if tab == nil {
		return f.emit(map[string]any{"instance_id": f.instance, "refused": "inventory"})
	}
	if !tab.holds(args.Siblings, args.Shared) {
		return f.emit(map[string]any{"instance_id": f.instance, "refused": "inventory"})
	}
	staged := &fakeRexWindow{}
	f.addLayout(staged, args.Split.Layout)
	if len(staged.Panes) != 1 {
		f.t.Fatalf("replace_absent layout = %#v", args.Split.Layout)
	}
	fresh := staged.Panes[0]
	tab.Panes = append(tab.Panes, fresh)
	split := map[string]any{"anchor_id": args.Split.AnchorID, "block_ids": []string{fresh.ID}, "split_ids": []string{f.nextID("split")}, "revision": 3}
	if f.lostReply == "replace_absent" {
		return "", errors.New("rex do: signal: killed")
	}
	return f.emit(map[string]any{"instance_id": f.instance, "result": split})
}

func (f *fakeRex) removeVacant(stdin string) (string, error) {
	f.t.Helper()
	f.calls = append(f.calls, "remove_vacant")
	if f.replaceErr != nil {
		return "", f.replaceErr
	}
	var args struct {
		Instance string   `json:"instance"`
		Session  string   `json:"session"`
		Window   string   `json:"window"`
		Shared   bool     `json:"shared"`
		Blocks   []string `json:"blocks"`
		Creator  string   `json:"creator"`
		Old      string   `json:"old"`
		Restored bool     `json:"restored"`
	}
	if err := json.Unmarshal([]byte(stdin), &args); err != nil {
		f.t.Fatalf("remove_vacant args %q: %v", stdin, err)
	}
	if args.Instance != f.instance {
		return f.emit(map[string]any{"instance_id": f.instance, "refused": "generation"})
	}
	session := f.session(args.Session)
	if session == nil {
		return f.emit(map[string]any{"instance_id": f.instance, "error": "session.attach: session not found (status=404 code=not_found)"})
	}
	var tab *fakeRexWindow
	for _, w := range session.Windows {
		if w.ID == args.Window {
			tab = w
		}
	}
	if tab == nil {
		return f.emit(map[string]any{"instance_id": f.instance, "refused": "inventory"})
	}
	if !tab.holds(args.Blocks, args.Shared) {
		return f.emit(map[string]any{"instance_id": f.instance, "refused": "inventory"})
	}
	oldIdx := slices.IndexFunc(tab.Panes, func(p fakeRexPane) bool { return p.ID == args.Old })
	if oldIdx < 0 {
		return f.emit(map[string]any{"instance_id": f.instance, "error": "com.superlogical.terminal.process: block not found (status=404 code=not_found)"})
	}
	if args.Restored && !tab.Panes[oldIdx].idle() && tab.Panes[oldIdx].Exit == nil || !args.Restored && tab.Panes[oldIdx].Exit == nil {
		return f.emit(map[string]any{"instance_id": f.instance, "refused": "running"})
	}
	if f.closeRefused {
		return f.emit(map[string]any{"instance_id": f.instance,
			"error": `block.close: stream response "control-7" failed: block is busy (status=409 code=conflict)`})
	}
	tab.Panes = slices.Delete(tab.Panes, oldIdx, oldIdx+1)
	if len(tab.Panes) == 0 {
		for wi, w := range session.Windows {
			if w.ID == tab.ID {
				session.Windows = slices.Delete(session.Windows, wi, wi+1)
				break
			}
		}
	}
	if f.lostReply == "remove_vacant" {
		return "", errors.New("rex do: signal: killed")
	}
	return f.emit(map[string]any{"instance_id": f.instance, "result": map[string]any{}})
}

func (f *fakeRex) addLayout(window *fakeRexWindow, node fakeRexLayoutNode) {
	if node.Split != nil {
		window.Directions = append(window.Directions, node.Split.Direction)
		window.Ratios = append(window.Ratios, node.Split.Ratio)
		f.addLayout(window, node.Split.Before)
		f.addLayout(window, node.Split.After)
		return
	}
	if node.Block == nil || node.Block.Flavor != rexTerminalCreator+".shell" {
		f.t.Fatalf("layout node is not a terminal block: %#v", node)
	}
	exit := node.Block.Options.Exit
	window.Panes = append(window.Panes, fakeRexPane{ID: f.nextID("block"), Label: node.Block.Label, Creator: rexTerminalCreator,
		Command: node.Block.Options.Command, Cwd: node.Block.Options.Cwd, Interactive: node.Block.Options.Interactive,
		KeptOnExit: exit != nil && exit.OnCompletion != nil && !*exit.OnCompletion, PID: os.Getpid()})
}

// detach takes every pane of the launched tab out of it, as
// session.detach_block does: the tab leaves the view and the panes keep running.
func (f *fakeRex) detach(tab *fakeRexWindow) {
	for _, s := range f.sessions {
		if i := slices.Index(s.Windows, tab); i >= 0 {
			s.Detached = append(s.Detached, tab.Panes...)
			s.Windows = slices.Delete(s.Windows, i, i+1)
		}
	}
}

func (f *fakeRex) removePane(session *fakeRexSession, id string) bool {
	if i := slices.IndexFunc(session.Detached, func(p fakeRexPane) bool { return p.ID == id }); i >= 0 {
		session.Detached = slices.Delete(session.Detached, i, i+1)
		return true
	}
	for wi, w := range session.Windows {
		for pi, p := range w.Panes {
			if p.ID != id {
				continue
			}
			w.Panes = slices.Delete(w.Panes, pi, pi+1)
			if len(w.Panes) == 0 {
				session.Windows = slices.Delete(session.Windows, wi, wi+1)
			}
			return true
		}
	}
	return false
}

// launched returns the one tab the backend created.
func (f *fakeRex) launched() *fakeRexWindow {
	f.t.Helper()
	for _, s := range f.sessions {
		for _, w := range s.Windows {
			if strings.HasPrefix(w.Label, "amq-") {
				return w
			}
		}
	}
	f.t.Fatal("no launched rex tab")
	return nil
}

func newFakeRexBackend(t *testing.T) (*RexBackend, *fakeRex) {
	t.Helper()
	f := &fakeRex{t: t, instance: "019c5a10-75d8-7eef-8db7-eeeeeeeeeeee", host: "019c5a10-75d8-7eef-8db7-4057000000a1"}
	for range 2 {
		f.sessions = append(f.sessions, &fakeRexSession{ID: f.nextID("session"), Windows: []*fakeRexWindow{{ID: f.nextID("window"), Label: "existing",
			Panes: []fakeRexPane{{ID: f.nextID("block"), Label: "shell", Creator: rexTerminalCreator}, {ID: f.nextID("block"), Label: "notes", Creator: "other.app"}}}}})
	}
	b := NewRexBackend("")
	b.run = f.run
	b.hostname = func() (string, error) { return "host.test", nil }
	return b, f
}

func rexCreateRequest(t *testing.T) CreateRequest {
	t.Helper()
	_, root := harnessRoot(t)
	project := t.TempDir()
	amq := filepath.Join(t.TempDir(), "amq")
	if err := os.WriteFile(amq, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	nonce := "019c5a10-75d8-7eef-8db7-5ee77f70e7a5"
	return CreateRequest{Root: root, ProjectRoot: project, Session: "collab", AMQPath: amq,
		Plan: Plan{Version: PlanVersion, Agents: []AgentPlan{
			{Handle: "claude", Argv: []string{"claude"}, Cwd: project, AdapterMode: AdapterModeMint, ResumePolicy: ResumeFresh, LaunchNonce: nonce, ConversationID: "019c5a10-75d8-7eef-8db7-5ee77f70e7a6"},
			{Handle: "codex", Argv: []string{"codex"}, Cwd: project, AdapterMode: AdapterModeMint, ResumePolicy: ResumeFresh, LaunchNonce: nonce, ConversationID: "019c5a10-75d8-7eef-8db7-5ee77f70e7a7"},
		}}}
}

// rexJournal is the journal of req's launch. A created journal carries the
// binding; an intent journal carries it as the candidate, or nothing.
func rexJournal(t *testing.T, req CreateRequest, binding *BindingRecord, phase JournalPhase) LaunchJournal {
	t.Helper()
	journal := LaunchJournal{Phase: phase, ProjectIdentity: req.ProjectRoot, Session: req.Session, Plan: req.Plan,
		LaunchNonce: req.Plan.Agents[0].LaunchNonce, HostIdentity: "host.test", InstanceIdentity: rexInstancePrefix + "019c5a10-75d8-7eef-8db7-eeeeeeeeeeee",
		Backend: LauncherRex, Profile: RexProfile().Identity()}
	if binding != nil {
		journal.HostIdentity, journal.InstanceIdentity, journal.Placement = binding.HostIdentity, binding.InstanceIdentity, binding.Placement
		if phase == JournalCreated {
			journal.Binding = binding
		} else {
			journal.CandidateBinding = binding
		}
	}
	var err error
	journal.RootIdentity, err = canonicalIdentity(req.Root.Base())
	if err != nil {
		t.Fatal(err)
	}
	journal.RootPhysical, err = fsq.StableTreeIdentityInfo(req.Root.FileInfo())
	if err != nil {
		t.Fatal(err)
	}
	return journal
}

func TestRexBackendLifecycleAndRecovery(t *testing.T) {
	b, f := newFakeRexBackend(t)
	req := rexCreateRequest(t)
	detect := b.Detect()
	if !detect.Available || detect.Profile.Identity() != "rex/darwin/v1" || detect.InstanceIdentity != rexInstancePrefix+f.instance {
		t.Fatalf("Detect = %#v", detect)
	}
	if err := detect.Validate(); err != nil {
		t.Fatal(err)
	}
	var persisted []BindingRecord
	req.PersistCandidate = func(binding BindingRecord) error {
		persisted = append(persisted, binding)
		return nil
	}
	created, err := b.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	if created.Outcome != OutcomeCreated || len(created.Binding.Resources.Resources) != 4 || created.Binding.InstanceIdentity != detect.InstanceIdentity {
		t.Fatalf("Create = %#v", created)
	}
	if host := created.Binding.Resources.Resources[3]; host != (ResourceIdentity{OpaqueID: rexHostPrefix + f.host}) {
		t.Fatalf("host resource = %#v", host)
	}
	if len(persisted) != 1 || !reflect.DeepEqual(persisted[0], created.Binding) {
		t.Fatalf("persisted candidates = %#v", persisted)
	}
	tab := f.launched()
	if tab.Panes[0].Label != "claude" || tab.Panes[1].Label != "codex" || !reflect.DeepEqual(tab.Directions, []string{"horizontal"}) || !reflect.DeepEqual(tab.Ratios, []float64{0.5}) {
		t.Fatalf("tab = %#v", tab)
	}
	for i, agent := range req.Plan.Agents {
		want := ResourceIdentity{OpaqueID: rexBlockPrefix + strings.TrimPrefix(tab.Panes[i].ID, "block:"), Agent: agent.Handle}
		if created.Binding.Resources.Resources[i+1] != want {
			t.Fatalf("resources = %#v", created.Binding.Resources)
		}
	}
	inspected, err := b.Inspect(InspectRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || inspected.Status != InspectPresent {
		t.Fatalf("Inspect = %#v, %v", inspected, err)
	}
	focused, err := b.Focus(FocusRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || focused.Outcome != OutcomeAttached || f.focused != tab.Panes[0].ID {
		t.Fatalf("Focus = %#v, %v; focused %q", focused, err, f.focused)
	}
	f.outside = true
	reclaimed, err := b.Reclaim(ReclaimRequest{Context: context.Background(), Journal: rexJournal(t, req, &created.Binding, JournalCreated), Root: req.Root})
	if err != nil || reclaimed.Status != ReclaimAdoptable || !reflect.DeepEqual(reclaimed.Binding, created.Binding) {
		t.Fatalf("Reclaim = %#v, %v; want binding %#v", reclaimed, err, created.Binding)
	}
	closed, err := b.Close(CloseRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || closed.Outcome != OutcomeClosed {
		t.Fatalf("Close = %#v, %v", closed, err)
	}
	inspected, err = b.Inspect(InspectRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || inspected.Status != InspectAbsent {
		t.Fatalf("Inspect after close = %#v, %v", inspected, err)
	}
	if len(f.sessions[0].Windows) != 1 || len(f.sessions[1].Windows) != 1 || len(f.sessions[0].Windows[0].Panes) != 2 {
		t.Fatalf("close changed unrelated windows: %#v", f.sessions)
	}
}

func TestRexCreateStartsEachPaneWithItsExactArgv(t *testing.T) {
	b, f := newFakeRexBackend(t)
	req := rexCreateRequest(t)
	req.Plan.Agents[0].Argv = []string{"claude", "--model", "a b", "q'uo\"te", "$HOME;x"}
	req.Plan.Agents[0].EnvOverlay = map[string]string{rexResumeTokenEnv: "inherited", "EXAMPLE": "two words"}
	original := cloneEnv(req.Plan.Agents[0].EnvOverlay)
	if _, err := b.Create(req); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(req.Plan.Agents[0].EnvOverlay, original) || req.Plan.Agents[1].EnvOverlay != nil {
		t.Fatalf("Create changed plan env: %#v", req.Plan.Agents)
	}
	amq, err := filepath.EvalSymlinks(req.AMQPath)
	if err != nil {
		t.Fatal(err)
	}
	root := req.Root.Base()
	want := [][]string{
		{"/usr/bin/env", "AMQ_INTERNAL_LAUNCH_NONCE=019c5a10-75d8-7eef-8db7-5ee77f70e7a5", "EXAMPLE=two words", "OSC7577_TOKEN=",
			amq, "coop", "exec", "--root", root, "--me", "claude", "claude", "--", "--model", "a b", "q'uo\"te", "$HOME;x"},
		{"/usr/bin/env", "AMQ_INTERNAL_LAUNCH_NONCE=019c5a10-75d8-7eef-8db7-5ee77f70e7a5", "OSC7577_TOKEN=",
			amq, "coop", "exec", "--root", root, "--me", "codex", "codex"},
	}
	tab := f.launched()
	for i, pane := range tab.Panes {
		if !reflect.DeepEqual(pane.Command, want[i]) || pane.Cwd != req.ProjectRoot || !pane.Interactive || !pane.KeptOnExit {
			t.Fatalf("pane %d = %#v, want command %q in %s, kept after exit", i, pane, want[i], req.ProjectRoot)
		}
	}
}

func TestRexServerRestartIsDifferentBackendContext(t *testing.T) {
	b, f := newFakeRexBackend(t)
	req := rexCreateRequest(t)
	created, err := b.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	f.instance = "019c5a10-75d8-7eef-8db7-ffffffffffff"
	if b.Detect().InstanceIdentity == created.Binding.InstanceIdentity {
		t.Fatal("server restart reused binding identity")
	}
	inspected, err := b.Inspect(InspectRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || inspected.Status != InspectUnknown || !inspected.ActionRequired || !strings.Contains(inspected.Evidence, "different backend context") {
		t.Fatalf("Inspect = %#v, %v", inspected, err)
	}
}

func TestRexListErrorIsUnknownNotAbsent(t *testing.T) {
	b, f := newFakeRexBackend(t)
	req := rexCreateRequest(t)
	created, err := b.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	f.inventoryErr = errors.New("injected failure")
	inspected, err := b.Inspect(InspectRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || inspected.Status != InspectUnknown || !inspected.ActionRequired {
		t.Fatalf("Inspect = %#v, %v", inspected, err)
	}
	f.inventoryErr = nil
	inspected, err = b.Inspect(InspectRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || inspected.Status != InspectPresent {
		t.Fatalf("Inspect after listing recovers = %#v, %v", inspected, err)
	}
}

func TestRexDetectUnavailableOutsidePane(t *testing.T) {
	b, f := newFakeRexBackend(t)
	f.outside = true
	detect := b.Detect()
	if detect.Available || len(detect.Degradations) != len(RexProfile().Capabilities) || detect.InstanceIdentity != rexInstancePrefix+f.instance || detect.HostIdentity != "host.test" {
		t.Fatalf("Detect = %#v", detect)
	}
	if err := detect.Validate(); err != nil {
		t.Fatal(err)
	}
}

// PR #1664 review: a failed probe reported unavailable with no reason.
func TestRexDetectExplainsFailedProbe(t *testing.T) {
	b, f := newFakeRexBackend(t)
	f.whoamiErr = errors.New("rex CLI not found")
	detect := b.Detect()
	if detect.Available || len(detect.Degradations) != len(RexProfile().Capabilities) || detect.Degradations[0].Reason != "rex CLI not found" {
		t.Fatalf("Detect = %#v", detect)
	}
	if err := detect.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestRexPlacementRowsSplitsVertical(t *testing.T) {
	b, f := newFakeRexBackend(t)
	req := rexCreateRequest(t)
	req.Placement = &Placement{Target: PlacementTargetNewWindow, Layout: PlacementLayoutRows}
	created, err := b.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	if tab := f.launched(); !reflect.DeepEqual(tab.Directions, []string{"vertical"}) || !reflect.DeepEqual(created.Binding.Placement.Effective, *req.Placement) {
		t.Fatalf("directions=%v placement=%#v", tab.Directions, created.Binding.Placement)
	}
}

func TestRexPlacementMainPutsTheFirstSeatOnTop(t *testing.T) {
	b, f := newFakeRexBackend(t)
	req := rexCreateRequest(t)
	req.Placement = &Placement{Layout: PlacementLayoutMain}
	if _, err := b.Create(req); err != nil {
		t.Fatal(err)
	}
	if tab := f.launched(); !reflect.DeepEqual(tab.Directions, []string{"vertical"}) || tab.Panes[0].Label != "claude" {
		t.Fatalf("directions=%v panes=%#v", tab.Directions, tab.Panes)
	}
	node := rexMainLayout([]rexLayoutBlock{{Label: "lead"}, {Label: "a"}, {Label: "b"}})
	if node.Split == nil || node.Split.Direction != "vertical" || node.Split.Ratio != 0.5 || node.Split.Before.Block.Label != "lead" ||
		node.Split.After.Split == nil || node.Split.After.Split.Direction != "horizontal" {
		t.Fatalf("main layout = %#v", node.Split)
	}
}

func TestRexPlacementStaggerIsUnsupported(t *testing.T) {
	b, f := newFakeRexBackend(t)
	req := rexCreateRequest(t)
	req.Placement = &Placement{Target: PlacementTargetNewWindow, Layout: PlacementLayoutColumns, StaggerMS: 250}
	_, err := b.Create(req)
	var definite *DefinitePreCreateError
	if !errors.As(err, &definite) || !strings.Contains(err.Error(), PlacementUnsupportedReason) || len(f.calls) != 0 {
		t.Fatalf("Create error = %v, calls %v", err, f.calls)
	}
}

// PR #1664 review: Reclaim found the layout by tab label and read a renamed
// tab as absent. It must recover by the recorded identities.
func TestRexReclaimByRecordedIdentity(t *testing.T) {
	for _, tc := range []struct {
		name      string
		candidate bool
		beside    bool
		mutate    func(f *fakeRex, tab *fakeRexWindow)
		want      ReclaimStatus
	}{
		{name: "exact match", candidate: true, mutate: func(*fakeRex, *fakeRexWindow) {}, want: ReclaimAdoptable},
		{name: "renamed tab", candidate: true, mutate: func(_ *fakeRex, tab *fakeRexWindow) { tab.Label = "renamed" }, want: ReclaimUnknown},
		{name: "extra pane", candidate: true, mutate: func(f *fakeRex, tab *fakeRexWindow) {
			tab.Panes = append(tab.Panes, fakeRexPane{ID: f.nextID("block"), Label: "shell", Creator: rexTerminalCreator})
		}, want: ReclaimIncomplete},
		{name: "missing pane", candidate: true, mutate: func(_ *fakeRex, tab *fakeRexWindow) { tab.Panes = tab.Panes[:1] }, want: ReclaimIncomplete},
		{name: "changed generation", candidate: true, mutate: func(f *fakeRex, _ *fakeRexWindow) { f.instance = "019c5a10-75d8-7eef-8db7-ffffffffffff" }, want: ReclaimForeign},
		{name: "everything gone", candidate: true, mutate: func(f *fakeRex, _ *fakeRexWindow) { f.sessions[0].Windows = f.sessions[0].Windows[:1] }, want: ReclaimAbsent},
		{name: "intent with same-label tab", mutate: func(*fakeRex, *fakeRexWindow) {}, want: ReclaimForeign},
		// Second review: a create whose result was lost leaves an intent only.
		// With that tab renamed, Reclaim read it as absent and a second tab followed.
		{name: "intent with renamed tab", mutate: func(_ *fakeRex, tab *fakeRexWindow) { tab.Label = "renamed" }, want: ReclaimUnknown},
		// Second review: only terminal panes were compared with the recorded ones.
		{name: "extra pane of another kind", candidate: true, mutate: func(f *fakeRex, tab *fakeRexWindow) {
			tab.Panes = append(tab.Panes, fakeRexPane{ID: f.nextID("block"), Label: "notes", Creator: "other.app"})
		}, want: ReclaimIncomplete},
		// Seen on a live server: detached panes leave the view and keep running.
		{name: "detached panes", candidate: true, mutate: func(f *fakeRex, tab *fakeRexWindow) { f.detach(tab) }, want: ReclaimUnknown},
		// The user owns the tab of a layout beside the launching pane.
		{name: "beside the launching pane", candidate: true, beside: true, mutate: func(f *fakeRex, tab *fakeRexWindow) {
			tab.Label = "renamed"
			tab.Panes = append(tab.Panes, fakeRexPane{ID: f.nextID("block"), Label: "mine", Creator: rexTerminalCreator})
		}, want: ReclaimAdoptable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, f := newFakeRexBackend(t)
			req := rexCreateRequest(t)
			own := f.sessions[0].Windows[0]
			if tc.beside {
				req.Placement = &Placement{Target: PlacementTargetCurrentWindow, Layout: PlacementLayoutColumns, LauncherPane: own.Panes[0].ID}
			}
			created, err := b.Create(req)
			if err != nil {
				t.Fatal(err)
			}
			var candidate *BindingRecord
			if tc.candidate {
				candidate = &created.Binding
			}
			tab := own
			if !tc.beside {
				tab = f.launched()
			}
			tc.mutate(f, tab)
			reclaimed, err := b.Reclaim(ReclaimRequest{Context: context.Background(), Journal: rexJournal(t, req, candidate, JournalIntent), Root: req.Root})
			if err != nil || reclaimed.Status != tc.want || reclaimed.Evidence == "" {
				t.Fatalf("Reclaim = %#v, %v; want %s", reclaimed, err, tc.want)
			}
			if tc.want == ReclaimAdoptable && !reflect.DeepEqual(reclaimed.Binding, created.Binding) {
				t.Fatalf("adopted binding = %#v, want candidate %#v", reclaimed.Binding, created.Binding)
			}
			if tc.candidate && tc.want != ReclaimAbsent && !reflect.DeepEqual(reclaimed.Resources, created.Binding.Resources.Resources) {
				t.Fatalf("evidence resources = %#v", reclaimed.Resources)
			}
		})
	}
}

// A retry can find a surviving Codex pane after a sibling has exited.
func TestCodexCloseChecksSurvivingRexPane(t *testing.T) {
	b, f := newFakeRexBackend(t)
	req := rexCreateRequest(t)
	created, err := b.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	tab := f.launched()
	tab.Panes = tab.Panes[1:]
	pane := &tab.Panes[0]
	pane.PID = 2345
	holder := &HolderIdentity{PID: pane.PID, ProcessStart: "1.123456000", BootID: "boot"}
	cwd, id, err := canonicalDirectory(req.ProjectRoot)
	if err != nil {
		t.Fatal(err)
	}
	binding := created.Binding
	block := strings.TrimPrefix(pane.ID, "block:")
	window, _, err := parseRexWindowResource(binding)
	if err != nil {
		t.Fatal(err)
	}
	ticket := ExecutionTicket{
		Handle: "codex", Backend: binding.Backend, Provider: CodexProvider, State: ExecutionAcknowledged,
		Cwd: cwd, CwdIdentity: id, ExecutionProcess: holder, PreSpawnAcquire: true,
		RexSeat: &rexExecution{Layout: binding.LaunchNonce, Block: block, Window: window, Instance: f.instance, Holder: holder},
	}
	stop := StopSeatsRequest{Root: req.Root, Binding: binding, StopLive: true, closeBackend: b}
	if err := stop.CheckCodexTerminal(t.Context(), ticket, LayoutCloseTarget{Handle: "codex", Resource: rexBlockPrefix + block}); err != nil {
		t.Fatal(err)
	}
}

// PR #1664 review: a tab can gain a user's own pane, so the changed inventory must refuse close.
func TestRexCloseRefusesChangedTab(t *testing.T) {
	b, f := newFakeRexBackend(t)
	req := rexCreateRequest(t)
	created, err := b.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	tab := f.launched()
	user := fakeRexPane{ID: f.nextID("block"), Label: "mine", Creator: rexTerminalCreator}
	tab.Panes = append(tab.Panes, user)
	before := slices.Clone(tab.Panes)
	closed, err := b.Close(CloseRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || closed.Outcome != OutcomeActionRequired {
		t.Fatalf("Close = %#v, %v", closed, err)
	}
	if !reflect.DeepEqual(tab.Panes, before) || f.launched() != tab {
		t.Fatalf("tab after close = %#v", tab)
	}
}

// PR #1664 review: the generation was checked before a mutation, not at it.
// A restart between the probe and creation must create nothing.
func TestRexGenerationChangeBeforeCreateCreatesNothing(t *testing.T) {
	b, f := newFakeRexBackend(t)
	f.onGuarded = func(int) { f.instance = "019c5a10-75d8-7eef-8db7-ffffffffffff" }
	_, err := b.Create(rexCreateRequest(t))
	var definite *DefinitePreCreateError
	if !errors.As(err, &definite) || len(f.sessions[0].Windows) != 1 {
		t.Fatalf("Create error = %v, windows %#v", err, f.sessions[0].Windows)
	}
}

// PR #1664 review: a failed creation closed the whole window as a rollback.
// It must leave every resource and return an uncertain error.
func TestRexFailedCreateIsUncertainWithoutCleanup(t *testing.T) {
	b, f := newFakeRexBackend(t)
	f.lostReply = "session.new_window"
	_, err := b.Create(rexCreateRequest(t))
	var definite *DefinitePreCreateError
	if err == nil || errors.As(err, &definite) {
		t.Fatalf("Create error = %v, want uncertain", err)
	}
	if f.calls[len(f.calls)-1] != "guarded session.new_window" || len(f.launched().Panes) != 2 {
		t.Fatalf("calls %v after failed creation", f.calls)
	}
}

// PR #1664 second review: a server restart between the inventory and a guarded
// call came back as a plain error, and one after the first closed pane still
// read "nothing was changed". Both are action required, and an interrupted
// close names the panes it closed.
func TestRexGenerationChangeDuringCloseOrFocusIsActionRequired(t *testing.T) {
	restart := func(f *fakeRex) { f.instance = "019c5a10-75d8-7eef-8db7-ffffffffffff" }
	for _, tc := range []struct {
		name       string
		arm        func(f *fakeRex)
		wantClosed int
	}{
		{name: "before the first pane", arm: func(f *fakeRex) { f.onGuarded = func(int) { restart(f) } }},
		{name: "after the first pane", wantClosed: 1, arm: func(f *fakeRex) {
			f.onGuarded = func(n int) {
				if n == 2 {
					restart(f)
				}
			}
		}},
		{name: "after the last pane", wantClosed: 2, arm: func(f *fakeRex) {
			f.onInventory = func(n int) {
				if n == 2 {
					restart(f)
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, f := newFakeRexBackend(t)
			req := rexCreateRequest(t)
			created, err := b.Create(req)
			if err != nil {
				t.Fatal(err)
			}
			var panes []string
			for _, pane := range f.launched().Panes {
				panes = append(panes, strings.TrimPrefix(pane.ID, "block:"))
			}
			f.guardedN, f.inventoryN = 0, 0
			tc.arm(f)
			closed, err := b.Close(CloseRequest{Binding: created.Binding, Root: req.Root})
			if err != nil || closed.Outcome != OutcomeActionRequired {
				t.Fatalf("Close = %#v, %v", closed, err)
			}
			want := "no pane was closed before it"
			if tc.wantClosed > 0 {
				want = "panes closed before it: " + strings.Join(panes[:tc.wantClosed], ", ")
			}
			if !strings.HasSuffix(closed.Reason, want) || strings.Contains(closed.Reason, "nothing was changed") {
				t.Fatalf("Close reason = %q, want suffix %q", closed.Reason, want)
			}
		})
	}
	b, f := newFakeRexBackend(t)
	req := rexCreateRequest(t)
	created, err := b.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	f.guardedN = 0
	f.onGuarded = func(int) { restart(f) }
	focused, err := b.Focus(FocusRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || focused.Outcome != OutcomeActionRequired || focused.Reason == "" || f.focused != "" {
		t.Fatalf("Focus = %#v, %v; focused %q", focused, err, f.focused)
	}
}

// PR #1664 second review: Inspect compared only terminal panes, so a tab that
// gained a pane of another kind read as present. Seen on a live server: panes
// detached from the tab leave the view and keep running, and read as absent.
func TestRexInspectSeesEveryBlockOfTheTab(t *testing.T) {
	for name, mutate := range map[string]func(f *fakeRex, tab *fakeRexWindow){
		"pane of another kind": func(f *fakeRex, tab *fakeRexWindow) {
			tab.Panes = append(tab.Panes, fakeRexPane{ID: f.nextID("block"), Label: "notes", Creator: "other.app"})
		},
		"detached panes": func(f *fakeRex, tab *fakeRexWindow) { f.detach(tab) },
	} {
		t.Run(name, func(t *testing.T) {
			b, f := newFakeRexBackend(t)
			req := rexCreateRequest(t)
			created, err := b.Create(req)
			if err != nil {
				t.Fatal(err)
			}
			mutate(f, f.launched())
			inspected, err := b.Inspect(InspectRequest{Binding: created.Binding, Root: req.Root})
			if err != nil || inspected.Status != InspectUnknown || !inspected.ActionRequired {
				t.Fatalf("Inspect = %#v, %v", inspected, err)
			}
		})
	}
}

// PR #1664 second review: Close went on when the tab identity carried another
// launch's nonce, because Inspect reports that as unknown, not as an error.
func TestRexCloseRefusesBindingWithForeignWindowNonce(t *testing.T) {
	b, f := newFakeRexBackend(t)
	req := rexCreateRequest(t)
	created, err := b.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	binding := created.Binding
	binding.Resources.Resources = slices.Clone(binding.Resources.Resources)
	window := &binding.Resources.Resources[0]
	window.OpaqueID = strings.TrimSuffix(window.OpaqueID, binding.LaunchNonce) + "019c5a10-75d8-7eef-8db7-5ee77f70e7ff"
	closed, err := b.Close(CloseRequest{Binding: binding, Root: req.Root})
	if err != nil || closed.Outcome != OutcomeActionRequired || len(f.launched().Panes) != 2 {
		t.Fatalf("Close = %#v, %v; panes %#v", closed, err, f.launched().Panes)
	}
}

// PR #1664 second review: a tab or pane identity listed twice was accepted and
// lookups took the first match. It is an inventory error, which reads as unknown.
func TestRexInventoryRefusesRepeatedIdentity(t *testing.T) {
	for _, kind := range []string{"window", "block"} {
		b, f := newFakeRexBackend(t)
		req := rexCreateRequest(t)
		created, err := b.Create(req)
		if err != nil {
			t.Fatal(err)
		}
		f.repeat = kind
		inspected, err := b.Inspect(InspectRequest{Binding: created.Binding, Root: req.Root})
		if err != nil || inspected.Status != InspectUnknown || !strings.Contains(inspected.Evidence, "twice") {
			t.Fatalf("%s listed twice: Inspect = %#v, %v", kind, inspected, err)
		}
	}
}

// PR #1664 second review: a relative amq path stayed relative, and a pane
// starts in its seat's directory.
func TestRexCreateStartsPanesWithAbsoluteAMQPath(t *testing.T) {
	b, f := newFakeRexBackend(t)
	req := rexCreateRequest(t)
	t.Chdir(filepath.Dir(req.AMQPath))
	want, err := filepath.EvalSymlinks(req.AMQPath)
	if err != nil {
		t.Fatal(err)
	}
	req.AMQPath = "./amq"
	if _, err := b.Create(req); err != nil {
		t.Fatal(err)
	}
	if command := f.launched().Panes[0].Command; !slices.Contains(command, want) {
		t.Fatalf("pane command = %q, want amq as %s", command, want)
	}
}

// PR #1664 review: an explicit launcher that is unavailable reported only
// launcher_not_available, with no reason. The reason is the one probe's.
func TestReconcileNamesWhyExplicitRexIsUnavailable(t *testing.T) {
	b, f := newFakeRexBackend(t)
	f.whoamiErr = errors.New("rex CLI not found")
	req := reconcileFixture(t, &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent})
	req.Launcher = LauncherRex
	req.Backends[LauncherRex] = b
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Reason != "launcher_not_available" || result.Detail != "" || result.Evidence != "rex: rex CLI not found" || !reflect.DeepEqual(f.calls, []string{"whoami"}) {
		t.Fatalf("result=%#v calls=%v", result, f.calls)
	}
}

// rexReconcileRequest reconciles one seat with b as the selected launcher.
func rexReconcileRequest(t *testing.T, b *RexBackend) ReconcileRequest {
	t.Helper()
	req := reconcileFixture(t, &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent})
	req.Launcher, req.Preferences, req.HostIdentity = LauncherRex, []string{LauncherRex}, RequestHostIdentity("host.test")
	req.Backends[LauncherRex] = b
	return req
}

func rexLaunchedTabs(f *fakeRex) int {
	tabs := 0
	for _, s := range f.sessions {
		for _, w := range s.Windows {
			if strings.HasPrefix(w.Label, "amq-") {
				tabs++
			}
		}
	}
	return tabs
}

// PR #1664 third review: Create probed the server again and made the tab on
// the generation it then saw, so a restart after the journal was written left
// a tab on a generation the journal does not name.
func TestReconcileCreatesNoRexTabOnAnotherGeneration(t *testing.T) {
	b, f := newFakeRexBackend(t)
	req := rexReconcileRequest(t, b)
	req.CrashHook = func(stage string) error {
		if stage == "journal_written" {
			f.instance = "019c5a10-75d8-7eef-8db7-ffffffffffff"
		}
		return nil
	}
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome == OutcomeCreated || !strings.Contains(result.Reason, "no tab was created") || rexLaunchedTabs(f) != 0 {
		t.Fatalf("result=%#v tabs=%d", result, rexLaunchedTabs(f))
	}
}

// PR #1664 third review: a session.list answer without its sessions list read
// as a server with no sessions, so a bound layout looked absent and Reconcile
// made a second tab.
func TestReconcileKeepsRexBindingWhenSessionListIsIncomplete(t *testing.T) {
	b, f := newFakeRexBackend(t)
	req := rexReconcileRequest(t, b)
	if result, err := Reconcile(req); err != nil || result.Outcome != OutcomeCreated {
		t.Fatalf("first launch: result=%#v err=%v", result, err)
	}
	f.noSessionList = true
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Reason != "inspect_unknown" || rexLaunchedTabs(f) != 1 {
		t.Fatalf("result=%#v tabs=%d", result, rexLaunchedTabs(f))
	}
}

// PR #1664 third review: Reconcile kept only the machine code of a refused
// focus or close, so the changed generation and the panes already closed
// never reached the operator.
func TestReconcileCarriesRexFocusAndCloseRefusalDetail(t *testing.T) {
	for _, tc := range []struct {
		name, reason, detail string
		arm                  func(*ReconcileRequest)
	}{
		{name: "focus", reason: "bound_resource_not_focused", detail: "this call changed nothing"},
		{name: "close", reason: "bound_resource_not_closed", detail: "no pane was closed before it", arm: func(req *ReconcileRequest) {
			req.Launcher, req.Rebind = LauncherTMux, true
			req.ConfirmRebind = func(BindingRecord, bool, string) (RebindDisposition, bool, error) { return RebindClose, true, nil }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, f := newFakeRexBackend(t)
			req := rexReconcileRequest(t, b)
			if result, err := Reconcile(req); err != nil || result.Outcome != OutcomeCreated {
				t.Fatalf("first launch: result=%#v err=%v", result, err)
			}
			f.onGuarded = func(int) { f.instance = "019c5a10-75d8-7eef-8db7-ffffffffffff" }
			var result ReconcileResult
			var err error
			if tc.arm != nil {
				tc.arm(&req)
				result, err = Reconcile(req)
			} else {
				// Focus needs a conversation that is safe to attach to, which
				// this fixture's adapter never records.
				binding, loadErr := LoadBinding(req.Root)
				if loadErr != nil {
					t.Fatal(loadErr)
				}
				_, _, _, _, err = chooseReconcileBackend(&req, nil, nil, binding, true, false, true, &result, new(bool))
			}
			if err != nil {
				t.Fatal(err)
			}
			if result.Reason != tc.reason || !strings.Contains(result.Detail, tc.detail) {
				t.Fatalf("reason=%q detail=%q", result.Reason, result.Detail)
			}
		})
	}
}

func TestReconcileAutoSelectsRexWhenInsideRex(t *testing.T) {
	tmux := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent}
	rex := &reconcileBackend{name: LauncherRex, inspect: InspectAbsent}
	req := reconcileFixture(t, tmux)
	req.Launcher = LauncherAuto
	req.Preferences = []string{LauncherTMux, LauncherRex}
	req.Backends[LauncherRex] = rex
	t.Setenv("CMUX_SURFACE_ID", "")
	t.Setenv("TERM_PROGRAM", "rex")
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Backend != LauncherRex || rex.creates != 1 || tmux.creates != 0 {
		t.Fatalf("result=%#v rex creates=%d tmux creates=%d", result, rex.creates, tmux.creates)
	}
}

func TestCloseVacantLayout(t *testing.T) {
	b, f := newFakeRexBackend(t)
	create := rexCreateRequest(t)
	created, err := b.Create(create)
	if err != nil {
		t.Fatal(err)
	}
	lease := mustAcquireLease(t, create.Root)
	if err := WriteBinding(create.Root, lease, created.Binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	req := LayoutCloseRequest{Root: create.Root, Session: create.Session, Backends: map[string]Backend{LauncherRex: b}, CheckRuntime: func(*fsq.DeliveryRoot, []LayoutCloseTarget) (string, string, error) { return "", "", nil }}
	req.Generation = "previous"
	if got := CloseLayout(req); got.ExitCode != 6 || got.Reason != "generation_mismatch" {
		t.Fatalf("generation mismatch: %+v", got)
	}
	req.Generation = created.Binding.LaunchNonce
	tab := f.launched()
	if got := CloseLayout(req); got.ExitCode != 6 || len(tab.Panes) != 2 {
		t.Fatalf("live seats: %+v", got)
	}
	for i := range tab.Panes {
		f.exitShell(&tab.Panes[i])
	}
	req.DryRun = true
	if got := CloseLayout(req); got.Outcome != "would_close" || got.Targets[0].Outcome != "planned" || len(tab.Panes) != 2 {
		t.Fatalf("preview: %+v", got)
	}
	req.DryRun = false
	// A lost reply after the first native close leaves the binding available
	// for a retry against the same generation.
	f.lostReply = "block.close"
	if got := CloseLayout(req); got.ExitCode != 6 || got.Binding != "retained" || got.Targets[0].Outcome != "unknown" || len(tab.Panes) != 1 {
		t.Fatalf("interrupted: %+v", got)
	}
	f.lostReply = ""
	if got := CloseLayout(req); got.Outcome != "closed" || got.Binding != "removed" || got.Targets[0].Outcome != "absent" || got.Targets[1].Outcome != "closed" {
		t.Fatalf("retry: %+v", got)
	}
	if _, err := LoadBinding(create.Root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("binding after retry: %v", err)
	}
}

func TestLocateSecondRexSeatFromItsSessionBinding(t *testing.T) {
	backend, server := newFakeRexBackend(t)
	req := rexCreateRequest(t)
	created, err := backend.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	writePrepareBinding(t, req.Root.Base(), created.Binding)
	backends := map[string]Backend{LauncherRex: backend}
	tab := server.launched()
	server.calls = nil
	location := LocateSeat(req.Root, "codex", backends)
	if location.Status != "known" || location.Backend != LauncherRex || location.Tab != tab.ID || location.Pane != tab.Panes[1].ID || !slices.Equal(server.calls, []string{"inventory"}) {
		t.Fatalf("second seat location = %+v, Rex calls = %v", location, server.calls)
	}
	server.restart("019c5a10-75d8-7eef-8db7-ffffffffffff", "")
	if stale := LocateSeat(req.Root, "codex", backends); stale.Status != "unknown" || stale.Pane != "" || stale.Reason == "" {
		t.Fatalf("replaced server location = %+v", stale)
	}
}

func TestRexOpensAndClosesSeatsBesideTheLaunchingPane(t *testing.T) {
	b, fake := newFakeRexBackend(t)
	tab := fake.sessions[0].Windows[0]
	own := slices.Clone(tab.Panes)
	req := rexCreateRequest(t)
	req.Placement = &Placement{Target: PlacementTargetCurrentWindow, Layout: PlacementLayoutColumns, LauncherPane: own[0].ID}
	created, err := b.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	if len(fake.sessions[0].Windows) != 1 || len(tab.Panes) != len(own)+len(req.Plan.Agents) {
		t.Fatalf("tabs = %d, panes = %+v", len(fake.sessions[0].Windows), tab.Panes)
	}
	if got, err := b.Inspect(InspectRequest{Binding: created.Binding, Root: req.Root}); err != nil || got.Status != InspectPresent {
		t.Fatalf("inspect = %+v, %v", got, err)
	}
	if got, err := b.Close(CloseRequest{Binding: created.Binding, Root: req.Root}); err != nil || got.Outcome == OutcomeActionRequired {
		t.Fatalf("close = %+v, %v", got, err)
	}
	if !reflect.DeepEqual(tab.Panes, own) || tab.Label != "existing" {
		t.Fatalf("tab after close = %+v", tab)
	}
}
