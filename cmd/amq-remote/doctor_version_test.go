package main

// Staff L2 and lead L4: an older endpoint's doctor note must not promise a
// refused or different candidate, or direct a hand-run endpoint to install
// another supervisor. The service-module tests exercise the real unit
// rendering and inspection; only the machine's service manager is stubbed.
import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/remote/ipc"
	"github.com/avivsinai/agent-message-queue/internal/remote/loginservice"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

const doctorTestRelease = "0.900.2"

func versionProbeRoot(t *testing.T) string {
	t.Helper()
	parent := filepath.Join("..", "..", "..", "d")
	if err := os.MkdirAll(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(parent, "r")
	if err != nil {
		t.Fatal(err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	root, err = filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.RemoveAll(root)
		_ = os.Remove(parent)
	})
	return root
}

func installVersionProbeService(t *testing.T, root string) string {
	t.Helper()
	serviceSandbox(t)
	path, err := loginservice.Path()
	if err != nil {
		t.Fatal(err)
	}
	if code, err := serviceInstall(root, path, false, io.Discard); code != 0 || err != nil {
		t.Fatalf("scratch service install: code=%d err=%v", code, err)
	}
	return "run `amq-remote service install --root " + shQuote(root) + "` again; it restarts the endpoint"
}

func TestDoctorNotesAnEndpointOfAnotherVersion(t *testing.T) {
	oldVersion := version
	version = doctorTestRelease
	t.Cleanup(func() { version = oldVersion })
	const manual = "stop `amq-remote up` for this root and start it again"
	for _, withService := range []bool{false, true} {
		name, remedy := "no service", manual
		if withService {
			name, remedy = "same-root service", ""
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", shortHome(t))
			root := versionProbeRoot(t)
			if withService {
				remedy = installVersionProbeService(t, root)
			}
			state := filepath.Join(root, stateDirName)
			if err := os.MkdirAll(state, 0o700); err != nil {
				t.Fatal(err)
			}
			server, err := ipc.Listen(state, nil)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() { _ = server.Serve(ctx) }()
			for _, tc := range []struct {
				name    string
				version string
				status  *selfupgrade.Status
				detail  string
			}{
				{name: "equal", version: doctorTestRelease, status: &selfupgrade.Status{DisabledReason: "--no-self-upgrade"}},
				{name: "newer endpoint", version: "99.0.0", status: &selfupgrade.Status{Enabled: true, State: selfupgrade.StateReady, CandidateVersion: doctorTestRelease},
					detail: "the endpoint for this root runs amq-remote 99.0.0; this amq-remote is " + version},
				{name: "predates", version: "0.0.1",
					detail: fmt.Sprintf("the endpoint runs amq-remote 0.0.1 (predates automatic self-refresh); %s once to move onto %s — later upgrades apply automatically.", remedy, version)},
				{name: "disabled", version: "0.0.1", status: &selfupgrade.Status{DisabledReason: "--no-self-upgrade"},
					detail: fmt.Sprintf("the endpoint runs amq-remote 0.0.1 with self-upgrade disabled (--no-self-upgrade); %s to restart onto %s.", remedy, version)},
				{name: "none", version: "0.0.1", status: &selfupgrade.Status{Enabled: true, State: selfupgrade.StateNone},
					detail: fmt.Sprintf("the endpoint runs amq-remote 0.0.1 and reports no refresh to %s (it sees no newer release at its install path); %s to restart onto %s.", version, remedy, version)},
				{name: "refused", version: "0.0.1", status: &selfupgrade.Status{Enabled: true, State: selfupgrade.StateHeld, CandidateVersion: doctorTestRelease, Reason: "candidate was already refused"},
					detail: fmt.Sprintf("the endpoint runs amq-remote 0.0.1 and reports no refresh to %s (candidate was already refused); %s to restart onto %s.", version, remedy, version)},
				{name: "unavailable", version: "0.0.1", status: &selfupgrade.Status{Enabled: true, State: selfupgrade.StateUnavailable, Reason: "installed locator is unreadable"},
					detail: fmt.Sprintf("the endpoint runs amq-remote 0.0.1 and reports no refresh to %s (installed locator is unreadable); %s to restart onto %s.", version, remedy, version)},
				{name: "ready", version: "0.0.1", status: &selfupgrade.Status{Enabled: true, State: selfupgrade.StateReady, CandidateVersion: doctorTestRelease},
					detail: fmt.Sprintf("the endpoint runs amq-remote 0.0.1 and will refresh to %s when idle (or %s now).", version, remedy)},
				{name: "ready with a live page", version: "0.0.1", status: &selfupgrade.Status{Enabled: true, State: selfupgrade.StateReady, CandidateVersion: doctorTestRelease, WaitingOn: "unread local confirmation page outcome"},
					detail: fmt.Sprintf("the endpoint runs amq-remote 0.0.1 and will refresh to %s when idle (waits for unread local confirmation page outcome; or %s now).", version, remedy)},
			} {
				t.Run(tc.name, func(t *testing.T) {
					server.SetVersion(tc.version)
					server.SetSelfUpgrade(func() *selfupgrade.Status { return tc.status })
					var detail, actualRemedy string
					noteEndpointVersion(func(_, _, text, advice string) {
						if detail != "" {
							t.Errorf("more than one version note: previous %q, then %q", detail, text)
						}
						detail, actualRemedy = text, advice
					}, root, state)
					wantRemedy := remedy
					if tc.name == "equal" {
						wantRemedy = ""
					}
					if detail != tc.detail || actualRemedy != wantRemedy {
						t.Fatalf("detail = %q\nremedy = %q\nwant detail = %q\nwant remedy = %q", detail, actualRemedy, tc.detail, wantRemedy)
					}
				})
			}
		})
	}
}
