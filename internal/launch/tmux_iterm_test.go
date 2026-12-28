package launch

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestTmuxFocusRequestsITermTab(t *testing.T) {
	const caller = "0DB3E4B2-9A44-4C55-8E33-1F2A3B4C5D6E"
	executable := filepath.Join(t.TempDir(), "tmux")
	quotedDir := filepath.Join(t.TempDir(), "it's")
	if err := os.Mkdir(quotedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{executable, filepath.Join(quotedDir, "tmux")} {
		if err := os.WriteFile(path, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const printed = "this run has no terminal for a person; from a terminal outside tmux, run tmux -L SOCKNAME attach-session -t =amq-project-demo"
	const target = `"$1|4242|SOCK"`
	for _, tt := range []struct {
		name, sessionID, socketName, binary, termProgram, check, tab, want string
		tabErr                                                             error
		off, checkFails, asked                                             bool
	}{
		{name: "requests the inspected session ID on its server and socket", tab: "requested\n", asked: true,
			want: "requested attach in a new iTerm tab: EXE -S SOCK attach-session -t '$1'"},
		{name: "opt-in off", off: true, want: printed},
		{name: "not in iTerm", termProgram: "Apple_Terminal", want: "no iTerm tab, this run is not in an iTerm pane; " + printed},
		{name: "session cannot be checked", checkFails: true, want: "no iTerm tab, tmux session $1 cannot be checked: can't find session; " + printed},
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
				return map[string]string{"TERM_PROGRAM": termProgram, "ITERM_SESSION_ID": "w0t1p0:" + caller}[name]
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
			result, err := b.Focus(FocusRequest{ITermTab: !tt.off, Binding: BindingRecord{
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
