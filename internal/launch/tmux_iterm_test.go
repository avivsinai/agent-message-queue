package launch

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTmuxFocusRequestsITermTab(t *testing.T) {
	const caller = "0DB3E4B2-9A44-4C55-8E33-1F2A3B4C5D6E"
	executable := filepath.Join(t.TempDir(), "tmux")
	quotedDir := filepath.Join(t.TempDir(), "it's")
	if err := os.Mkdir(quotedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{executable, filepath.Join(quotedDir, "tmux")} {
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const printed = "this run has no terminal for a person; from a terminal outside tmux, run tmux -L SOCKNAME attach-session -t =amq-project-demo"
	const target = `"$1|4242|SOCK"`
	for _, tt := range []struct {
		name, sessionID, socketName, binary, termProgram, itermSession, tmux, check, tab, want string
		tabErr                                                                                 error
		off, interactive, checkFails, asked                                                    bool
	}{
		{name: "requests the inspected session ID on its server and socket", tab: "requested\n", asked: true,
			want: "requested attach in a new iTerm tab: EXE -S SOCK attach-session -t '$1'"},
		{name: "opt-in off", off: true, want: printed},
		{name: "a person's terminal attaches in place", interactive: true},
		{name: "inside tmux switches the client", tmux: "/tmp/tmux-501/default,1,0"},
		{name: "not in iTerm", termProgram: "Apple_Terminal", want: "no iTerm tab, this run is not in an iTerm pane; " + printed},
		{name: "an iTerm session ID without a UUID", itermSession: "w0t1p0:not-a-uuid", want: "no iTerm tab, this run is not in an iTerm pane; " + printed},
		{name: "session cannot be checked", checkFails: true, want: "no iTerm tab, tmux session $1 cannot be checked: can't find session; " + printed},
		{name: "session gone after the inspection", check: "|4242|SOCK", want: "no iTerm tab, tmux session $1 is gone; " + printed},
		{name: "a new session reuses the name", check: "$2|4242|SOCK", want: `no iTerm tab, tmux reports session, server pid and socket "$2|4242|SOCK", not ` + target + "; " + printed},
		{name: "a restarted server", check: "$1|5151|SOCK", want: `no iTerm tab, tmux reports session, server pid and socket "$1|5151|SOCK", not ` + target + "; " + printed},
		{name: "another server socket", check: "$1|4242|/tmp/other", want: `no iTerm tab, tmux reports session, server pid and socket "$1|4242|/tmp/other", not ` + target + "; " + printed},
		{name: "iTerm is not running", tab: "not-running", asked: true, want: "no iTerm tab, iTerm is not running; " + printed},
		{name: "no iTerm window holds the session", tab: "no-window", asked: true, want: "no iTerm tab, no iTerm window holds this run's session; " + printed},
		{name: "unknown answer", tab: "done", asked: true, want: `no iTerm tab, osascript answered "done"; ` + printed},
		{name: "osascript fails", tab: "execution error: iTerm got an error: AppleEvent handler failed. (-10000)", tabErr: errors.New("exit status 1"), asked: true,
			want: "no iTerm tab, osascript failed: exit status 1: execution error: iTerm got an error: AppleEvent handler failed. (-10000); " + printed},
		{name: "Automation refused", tab: "execution error: Not authorized to send Apple events to iTerm. (-1743)", tabErr: errors.New("exit status 1"), asked: true,
			want: "no iTerm tab, macOS does not let this terminal control iTerm (Privacy & Security > Automation); " + printed},
		{name: "timeout leaves the tab uncertain", tabErr: context.DeadlineExceeded, asked: true,
			want: "iTerm did not answer within 5s, so a tab may have opened (a first macOS Automation prompt waits for an answer); " + printed},
		{name: "hostile session ID", sessionID: "$1';touch x'", want: `no iTerm tab, tmux session ID "$1';touch x'" is not exact; ` + printed},
		{name: "hostile socket", socketName: "a b", want: `no iTerm tab, "SOCK" holds a byte that a tab command does not take; ` + strings.Replace(printed, "SOCKNAME", "'a b'", 1)},
		{name: "hostile executable", binary: filepath.Join(quotedDir, "tmux"), want: `no iTerm tab, "EXE" holds a byte that a tab command does not take; ` + printed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sessionID, socketName, binary, termProgram := cmp.Or(tt.sessionID, "$1"), cmp.Or(tt.socketName, "amq-test"), cmp.Or(tt.binary, executable), cmp.Or(tt.termProgram, "iTerm.app")
			b := NewTmuxBackend(binary)
			b.socketName = socketName
			b.hostname = func() (string, error) { return "host", nil }
			b.getenv = func(name string) string {
				return map[string]string{"TERM_PROGRAM": termProgram, "ITERM_SESSION_ID": cmp.Or(tt.itermSession, "w0t1p0:"+caller), "TMUX": tt.tmux}[name]
			}
			replace := strings.NewReplacer("SOCKNAME", socketName, "SOCK", b.socketPath(), "EXE", binary).Replace
			var checks []string
			b.run = func(_ context.Context, args ...string) (string, error) {
				if args[0] != "-L" || args[1] != socketName {
					t.Fatalf("tmux query left the inspected server: %v", args)
				}
				args = args[2:]
				switch args[0] {
				case "has-session":
					return "", nil
				case "show-environment":
					return "AMQ_LAUNCH_NONCE=nonce\n", nil
				case "list-panes":
					return sessionID + "|amq-project-demo|%1|claude\n", nil
				case "list-clients":
					return "/dev/ttys001\n", nil
				case "switch-client":
					return "", nil
				case "display-message":
					switch args[len(args)-1] {
					case "#{pid}":
						return "4242\n", nil
					case tmuxFormat("pid", "start_time"):
						return "4242|1700000000\n", nil
					}
					checks = append(checks, strings.Join(args, " "))
					if tt.checkFails {
						return "can't find session", errors.New("can't find session")
					}
					return replace(cmp.Or(tt.check, sessionID+"|4242|SOCK")) + "\n", nil
				}
				t.Fatalf("unexpected tmux query %v", args)
				return "", nil
			}
			var tabs [][]string
			b.openITermTab = func(_ context.Context, args ...string) (string, error) {
				tabs = append(tabs, args)
				return tt.tab, tt.tabErr
			}
			resources, err := b.withServerEpoch(context.Background(), []ResourceIdentity{
				{OpaqueID: tmuxSessionResource(sessionID, "amq-project-demo")}, {OpaqueID: tmuxPaneResource("%1"), Agent: "claude"},
			})
			if err != nil {
				t.Fatal(err)
			}
			result, err := b.Focus(FocusRequest{ITermTab: !tt.off, Interactive: tt.interactive, Binding: BindingRecord{
				Version: BindingVersion, Backend: LauncherTMux, HostIdentity: "host", InstanceIdentity: "tmux-socket:" + b.socketPath(),
				Profile: TmuxProfile().Identity(), LaunchNonce: "nonce", Resources: ResourceIdentitySet{Version: ResourceSetVersion, Resources: resources},
			}})
			if err != nil || result.Outcome != OutcomeAttached || result.Evidence != replace(tt.want) {
				t.Fatalf("focus = %#v, %v\nwant evidence %q", result, err, replace(tt.want))
			}
			var wantTabs [][]string
			if tt.asked {
				wantTabs = [][]string{{caller, binary, "-S", b.socketPath(), "attach-session", "-t", "$1"}}
			}
			if !reflect.DeepEqual(tabs, wantTabs) {
				t.Fatalf("iTerm tab requests = %q, want %q", tabs, wantTabs)
			}
			for _, check := range checks {
				if check != "display-message -p -t $1 #{session_id}|#{pid}|#{socket_path}" {
					t.Fatalf("session check = %q", checks)
				}
			}
		})
	}
}

// The tab command reaches iTerm only as osascript arguments to a fixed
// script that quotes each one, so no value becomes script text or shell
// syntax. Without the quotes, a profile that runs the command in a login
// shell turns -t $12 into -t 2, another session.
// The fake osascript cannot catch an AppleScript error, such as a loop over
// a live reference to iTerm's windows; only a run on a real iTerm proves the
// script itself.
const wantITermTabScript = `on run argv
	if application id "com.googlecode.iterm2" is not running then return "not-running"
	set callerID to item 1 of argv
	set cmd to ""
	repeat with i from 2 to count of argv
		set cmd to cmd & quoted form of (item i of argv) & " "
	end repeat
	tell application id "com.googlecode.iterm2"
		set winIDs to (get id of windows)
		repeat with i from 1 to (count of winIDs)
			set w to first window whose id is (item i of winIDs)
			repeat with t in tabs of w
				if (id of sessions of t) contains callerID then
					tell w to create tab with default profile command cmd
					return "requested"
				end if
			end repeat
		end repeat
	end tell
	return "no-window"
end run`

func TestITermTabScriptTakesValuesAsArguments(t *testing.T) {
	if itermTabScript != wantITermTabScript {
		t.Fatalf("tab script = %s\nwant the fixed script that quotes each word:\n%s", itermTabScript, wantITermTabScript)
	}
	bin, argv := t.TempDir(), filepath.Join(t.TempDir(), "argv")
	t.Setenv("PATH", bin)
	t.Setenv("FAKE_OSASCRIPT_ARGV", argv)
	args := []string{"0DB3E4B2-9A44-4C55-8E33-1F2A3B4C5D6E", "/opt/tmux", "-S", "/tmp/tmux-501/amq", "attach-session", "-t", "$12"}
	for _, tt := range []struct {
		name, script, want string
		timeout            time.Duration
		err                error
	}{
		{name: "answers", script: `printf '%s\0' "$@" >"$FAKE_OSASCRIPT_ARGV"; echo requested`, timeout: backendCommandTimeout, want: "requested\n"},
		{name: "a hung request ends at the deadline", script: "exec /bin/sleep 5", timeout: 100 * time.Millisecond, err: context.DeadlineExceeded},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(bin, "osascript"), []byte("#!/bin/sh\n"+tt.script+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), tt.timeout)
			defer cancel()
			if out, err := NewTmuxBackend("tmux").openITermTab(ctx, args...); out != tt.want || !errors.Is(err, tt.err) {
				t.Fatalf("osascript = %q, %v; want %q, %v", out, err, tt.want, tt.err)
			}
		})
	}
	raw, err := os.ReadFile(argv)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00"), append([]string{"-e", itermTabScript}, args...); !slices.Equal(got, want) {
		t.Fatalf("osascript argv = %q\nwant %q", got, want)
	}
}
