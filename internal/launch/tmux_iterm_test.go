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
	requested := []string{caller, "EXE", "-S", "SOCK", "attach-session", "-t", "$1"}
	const printed = "this run has no terminal for a person; from a terminal outside tmux, run tmux -L SOCKNAME attach-session -t =amq-project-demo"
	for _, tt := range []struct {
		name, sessionID, socketName, binary, termProgram, check, tab, want string
		tabErr                                                             error
		off                                                                bool
		wantArgv                                                           []string
	}{
		{name: "requests the inspected session ID on its socket", check: "SID|SOCK", tab: "requested\n",
			want: "requested attach in a new iTerm tab: EXE -S SOCK attach-session -t '$1'", wantArgv: requested},
		{name: "opt-in off", off: true, want: printed},
		{name: "not in iTerm", termProgram: "Apple_Terminal", want: "no iTerm tab, this run is not in an iTerm pane; " + printed},
		{name: "session gone at the check", want: "no iTerm tab, tmux session $1 is gone: can't find session; " + printed},
		{name: "a new session reuses the name", check: "$2|SOCK", want: `no iTerm tab, tmux reports session "$2" on socket "SOCK", not $1 on SOCK; ` + printed},
		{name: "another server socket", check: "SID|/tmp/other", want: `no iTerm tab, tmux reports session "$1" on socket "/tmp/other", not $1 on SOCK; ` + printed},
		{name: "iTerm is not running", check: "SID|SOCK", tab: "not-running", want: "no iTerm tab, iTerm is not running; " + printed, wantArgv: requested},
		{name: "timeout leaves the tab uncertain", check: "SID|SOCK", tabErr: context.DeadlineExceeded, want: "iTerm did not answer within 5s, so a tab may have opened; " + printed, wantArgv: requested},
		{name: "Automation refused", check: "SID|SOCK", tab: "execution error: Not authorized to send Apple events to iTerm. (-1743)", tabErr: errors.New("exit status 1"),
			want: "no iTerm tab, macOS does not let this terminal control iTerm (Privacy & Security > Automation); " + printed, wantArgv: requested},
		{name: "hostile session ID", sessionID: "$1';touch x'", check: "SID|SOCK", want: `no iTerm tab, tmux session ID "$1';touch x'" is not exact; ` + printed},
		{name: "hostile socket", socketName: "a b", check: "SID|SOCK", want: `no iTerm tab, "SOCK" holds a byte that a tab command does not take; ` + strings.Replace(printed, "SOCKNAME", "'a b'", 1)},
		{name: "hostile executable", binary: filepath.Join(quotedDir, "tmux"), check: "SID|SOCK", want: `no iTerm tab, "EXE" holds a byte that a tab command does not take; ` + printed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sessionID, socketName, binary, termProgram := cmp.Or(tt.sessionID, "$1"), cmp.Or(tt.socketName, "amq-test"), cmp.Or(tt.binary, executable), cmp.Or(tt.termProgram, "iTerm.app")
			b := NewTmuxBackend(binary)
			b.socketName = socketName
			b.hostname = func() (string, error) { return "host", nil }
			b.getenv = func(name string) string {
				return map[string]string{"TERM_PROGRAM": termProgram, "ITERM_SESSION_ID": "w0t1p0:" + caller}[name]
			}
			replace := strings.NewReplacer("SOCKNAME", socketName, "SOCK", b.socketPath(), "EXE", binary, "SID", sessionID).Replace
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
					checks = append(checks, strings.Join(args, " "))
					if tt.check == "" {
						return "can't find session", errors.New("can't find session")
					}
					return replace(tt.check) + "\n", nil
				}
				t.Fatalf("unexpected tmux query %v", args)
				return "", nil
			}
			var tabs [][]string
			b.openITermTab = func(_ context.Context, args ...string) (string, error) {
				tabs = append(tabs, args)
				return tt.tab, tt.tabErr
			}
			result, err := b.Focus(FocusRequest{ITermTab: !tt.off, Binding: BindingRecord{
				Version: BindingVersion, Backend: LauncherTMux, HostIdentity: "host", InstanceIdentity: "tmux-socket:" + b.socketPath(),
				Profile: TmuxProfile().Identity(), LaunchNonce: "nonce",
				Resources: ResourceIdentitySet{Version: ResourceSetVersion, Resources: []ResourceIdentity{
					{OpaqueID: tmuxSessionResource(sessionID, "amq-project-demo")}, {OpaqueID: tmuxPaneResource("%1"), Agent: "claude"},
				}},
			}})
			if err != nil || result.Outcome != OutcomeAttached || result.Evidence != replace(tt.want) {
				t.Fatalf("focus = %#v, %v\nwant evidence %q", result, err, replace(tt.want))
			}
			var wantTabs [][]string
			if tt.wantArgv != nil {
				argv := make([]string, len(tt.wantArgv))
				for i, arg := range tt.wantArgv {
					argv[i] = replace(arg)
				}
				wantTabs = [][]string{argv}
			}
			if !reflect.DeepEqual(tabs, wantTabs) {
				t.Fatalf("iTerm tab requests = %q, want %q", tabs, wantTabs)
			}
			for _, check := range checks {
				if check != "display-message -p -t $1 #{session_id}|#{socket_path}" {
					t.Fatalf("session check = %q", checks)
				}
			}
		})
	}
}
