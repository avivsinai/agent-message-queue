//go:build darwin || linux

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"golang.org/x/sys/unix"
)

// Bead agent-message-queue-vd4.3 (surface audit, codex-cli 0.163.0): a
// doorbell at Codex's "Trust this folder?" dialog quit Codex. coop exec now
// writes a Startup marker before exec, and the wake holds until Codex
// records the decision in config.toml, with no hook installed.
func TestCodexTrustDialogHoldsTheDoorbellUntilTrustIsRecorded(t *testing.T) {
	h, config, real, marker := newCodexProperModeHarness(t)
	// #1180 review: a directory saved as untrusted still opens on Codex's
	// restricted trust dialog, so it gets the marker too.
	untrusted := "[projects.\"" + real + "\"]\ntrust_level = \"untrusted\"\n"
	writeCodexConfigForTest(t, config, untrusted)
	syncStartupMarkerForTest(t, h.root, []string{"-c", "check_for_update_on_startup=false", "-s", "read-only"})
	if err := os.Chtimes(marker, h.now, h.now); err != nil {
		t.Fatalf("no Startup marker for an untrusted checkout: %v", err)
	}

	h.send("a", format.PriorityUrgent)
	h.scan(h.cfg)
	if len(h.injected) != 0 {
		t.Fatalf("typed %q into the trust dialog", h.injected)
	}

	// #1180 review: a half-written config.toml proves nothing, so the hold
	// stays.
	if err := os.WriteFile(config, []byte("[projects.\""), 0o600); err != nil {
		t.Fatal(err)
	}
	h.advance(wakeDialogRecheck)
	h.scan(h.cfg)
	if len(h.injected) != 0 {
		t.Fatalf("typed %q after the trust file became unreadable", h.injected)
	}
	// PR #1204 Codex review: another terminal drains during the dialog.
	// That drain follows no doorbell typed after the release, so it does
	// not prove that Codex accepts input.
	h.drain()
	h.advance(wakeDialogRecheck)
	h.scan(h.cfg)
	if len(h.injected) != 0 {
		t.Fatalf("typed %q into the trust dialog after another terminal drained", h.injected)
	}
	h.send("late", format.PriorityUrgent)

	trusted := "[projects.\"" + real + "\"]\ntrust_level = \"trusted\"\n"
	writeCodexConfigForTest(t, config, trusted)
	// W1 review (Pro finding 1): the trust record is shared by every
	// terminal, so another terminal's answer released this terminal's
	// open trust screen. Only a prompt hook of this launch releases it.
	h.advance(wakeDialogRecheck)
	h.scan(h.cfg)
	if len(h.injected) != 0 {
		t.Fatalf("typed %q after the shared trust record changed", h.injected)
	}
	// The next launch with trusted input and a known-safe update decision
	// removes the leftover trust marker.
	syncStartupMarkerForTest(t, h.root, []string{"-c", "check_for_update_on_startup=false"})
	if _, err := os.Lstat(marker); !os.IsNotExist(err) {
		t.Fatalf("Startup marker left after a launch with no dialog: %v", err)
	}

	// #1180 ruling: a directory that stays untrusted has no readiness
	// signal without the Codex SessionStart hook; after 10 minutes the
	// existing aging applies: input still held, attention output instead.
	writeCodexConfigForTest(t, config, untrusted)
	syncStartupMarkerForTest(t, h.root, []string{"-c", "check_for_update_on_startup=false"})
	if err := os.Chtimes(marker, h.now, h.now); err != nil {
		t.Fatal(err)
	}
	rang := len(h.injected)
	h.send("b", format.PriorityUrgent)
	h.advance(wakeDialogQuietHold)
	h.scan(h.cfg)
	if len(h.injected) != rang || h.cfg.dialogHold != wakeDialogUnknown {
		t.Fatalf("aged untrusted hold: injected %q, dialog state %v; want held with attention", h.injected[rang:], h.cfg.dialogHold)
	}
}

// Live run on amq 0.110.0, 2026-10-25 (codex-cli 0.145.0 and 0.163.0): in a
// folder outside any git checkout Codex asks whether to trust it on every
// start and records nothing, but coop exec wrote no Startup marker. The
// doorbell answered the dialog, Codex quit, and the rest of the doorbell ran
// in the parent shell.
func TestCodexStartOutsideAGitCheckoutHoldsTheDoorbell(t *testing.T) {
	h, _, real, marker := newCodexProperModeHarness(t)
	if err := os.Remove(filepath.Join(real, ".git")); err != nil {
		t.Fatal(err)
	}
	syncStartupMarkerForTest(t, h.root, []string{"-c", "check_for_update_on_startup=false"})
	if err := os.Chtimes(marker, h.now, h.now); err != nil {
		t.Fatalf("no Startup marker outside a git checkout: %v", err)
	}
	h.send("a", format.PriorityUrgent)
	h.scan(h.cfg)
	if len(h.injected) != 0 {
		t.Fatalf("typed %q into the trust dialog of a folder outside git", h.injected)
	}
}

// Field: a resumed Codex 0.179.0 seat outside git was held with update_prompt
// even with update checks off. The pending folder-trust screen must name the
// trust remedy instead of an update remedy that cannot release it.
func TestCodexPendingTrustNamesTrustScreen(t *testing.T) {
	_, config, real, _ := newCodexProperModeHarness(t)
	if err := os.Remove(filepath.Join(real, ".git")); err != nil {
		t.Fatal(err)
	}
	const thread = "01a165af-5f6d-7270-bb60-671490b46ea1"
	// The resume-directory probe reads all three replies before pending trust
	// returns. Removing them changes the marker kind to resume_dir.
	configRead := `{"id":4,"result":{"config":{"check_for_update_on_startup":false,"tui":{"resume_cwd":"current"}}}}`
	bin := fakeCodexForTest(t, filepath.Dir(config), "0.179.0", emptyCodexHooksForTest(), `{"id":3,"result":{"requirements":null}}`, configRead)
	// A newer cached release keeps update uncertainty in force. Pending trust
	// must still name its own screen rather than the update screen.
	cache := fmt.Sprintf(`{"latest_version":"0.180.0","last_checked_at":%q,"dismissed_version":null}`, time.Now().UTC().Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(filepath.Dir(config), codexVersionFile), []byte(cache), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-c", "check_for_update_on_startup=false", "-c", `tui.resume_cwd="current"`, "--dangerously-bypass-approvals-and-sandbox", "resume", thread}
	marker, hold := startupDialogMarkerFor(bin, args, real, false, nil)
	if !hold || marker.Kind != "" {
		t.Fatalf("pending-trust marker = %+v, hold %v; want the legacy trust kind", marker, hold)
	}
	release := codexStartupHoldRelease(marker)
	if !strings.Contains(release, "trust the folder") || !strings.Contains(release, codexStartupHookRelease) ||
		!strings.Contains(release, "update prompt") || !strings.Contains(release, "its default choice runs the upgrade") ||
		!strings.Contains(release, "hook review") || !strings.Contains(release, "outside a git checkout, where AMQ cannot read Codex's decision") ||
		strings.Contains(release, codexUpdateCheckKey) || strings.Contains(release, ";") {
		t.Fatalf("pending-trust release advice = %q", release)
	}
}

// Live run on amq 0.110.0, 2026-10-25 (codex-cli 0.163.0): a seat restarted
// in an already trusted checkout showed Codex's update prompt, whose default
// choice runs brew upgrade, and coop exec wrote no Startup marker. A seat
// whose installed version AMQ cannot verify holds the
// doorbell, Codex's trust record does not release it, and the Codex dialog
// hook's first-turn close does.
func TestCodexUnknownVersionOnATrustedSeatHoldsTheDoorbell(t *testing.T) {
	h, config, real, marker := newCodexProperModeHarness(t)
	trusted := "[projects.\"" + real + "\"]\ntrust_level = \"trusted\"\n"
	writeCodexConfigForTest(t, config, trusted)
	// An explicit CLI setting is not proof that higher policy permits it.
	// Unlike the trust-only fixtures, this calls the full startup producer.
	if err := syncStartupDialogMarker(h.root, "codex", filepath.Join(t.TempDir(), "codex"), []string{"-c", "check_for_update_on_startup=false"}, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(marker, h.now, h.now); err != nil {
		t.Fatalf("no Startup marker for a possible update prompt: %v", err)
	}
	h.send("a", format.PriorityUrgent)
	h.scan(h.cfg)
	if len(h.injected) != 0 {
		t.Fatalf("typed %q into a possible update prompt", h.injected)
	}

	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	h.advance(wakeDialogRecheck)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("full doorbells after the dialog hook closed the marker = %d, want 1", got)
	}
}

// Bead agent-message-queue-uue (live check on codex-cli 0.164.0, findings 1
// and 3): after the person trusts the folder, Codex 0.164 shows "Hooks need
// review", so a trust record no longer means the seat accepts input. A
// 0.164 or unverified seat starts clear only when the update prompt is
// ruled out, the directory trust is recorded, and Codex's own hooks/list
// shows no hook to review; otherwise it gets the marker only the dialog
// hook releases.
func TestCodex164StartupNeedsTrustAndNativeHookReview(t *testing.T) {
	hooks := func(statuses ...string) string {
		var list []string
		for _, status := range statuses {
			list = append(list, codexHookForTest(status))
		}
		return `{"id":2,"result":{"data":[{"cwd":%q,"hooks":[` + strings.Join(list, ",") + `],"warnings":[],"errors":[]}]}}`
	}
	const noRequirements = `{"id":3,"result":{"supportsIndependentSpeedModes":true,"requirements":null}}`
	for _, tc := range []struct {
		name         string
		version      string
		hooks        string // the hooks/list reply line, %s the checkout
		requirements string // the configRequirements/read reply line
		config       string // the config/read reply line, or "" for the seat's -c false in effect
		kind         string // the marker kind, or "" for none
		// linkHooks, when set, is the hooks/list reply for a logical
		// spelling of the checkout (%s that spelling): a symlink that is the
		// working directory, or with cdTopLevel the -C directory below a
		// top-level symlink.
		linkHooks  string
		cdTopLevel bool
	}{
		{"every hook trusted", "0.164.0", hooks("trusted"), noRequirements, "", "", "", false},
		{"managed hooks only", "0.164.0", hooks("managed"), noRequirements, "", "", "", false},
		{"one hook untrusted", "0.164.0", hooks("trusted", "untrusted"), noRequirements, "", wakeStartupKindReview, "", false},
		{"hooks/list error", "0.164.0", `{"id":2,"error":{"code":-32603,"message":"failed to load hooks for %s"}}`, noRequirements, "", wakeStartupKindReview, "", false},
		// Review finding (bead agent-message-queue-uue): from a symlinked
		// working directory AMQ asked hooks/list for the logical path, while
		// the TUI asks for its physical cwd, where the project hooks are
		// untrusted.
		{"symlinked cwd, physical project hooks untrusted", "0.164.0", hooks("untrusted"), noRequirements, "", wakeStartupKindReview, hooks("trusted"), false},
		// Review finding (bead agent-message-queue-uue): the TUI
		// canonicalizes a -C directory and keeps the logical spelling only
		// below a symlink with a grandparent (utils/absolute-path/src/lib.rs:
		// 210-227 at rust-v0.164.0), so under macOS /var it asks for the
		// /private realpath, where the project hooks are untrusted.
		{"-C under a top-level symlink, realpath project hooks untrusted", "0.164.0", hooks("untrusted"), noRequirements, "", wakeStartupKindReview, hooks("trusted"), true},
		// Field: every 0.164 seat held until typed after v0.112.0 (bead
		// agent-message-queue-uue). The seat carries AMQ's
		// check_for_update_on_startup=false, which no requirement pins on,
		// so no update prompt can show on any version.
		{"unverified release, update check off, requirements clear", "0.165.0", hooks("trusted"),
			`{"id":3,"result":{"supportsIndependentSpeedModes":true,"requirements":{"checkForUpdateOnStartup":null,"allowManagedHooksOnly":null}}}`, "", "", "", false},
		{"requirements pin the update check on", "0.165.0", hooks("trusted"),
			`{"id":3,"result":{"supportsIndependentSpeedModes":true,"requirements":{"checkForUpdateOnStartup":true}}}`, "", wakeStartupKindUpdate, "", false},
		// Review finding (bead agent-message-queue-uue): legacy managed
		// layers rank above session flags (config/src/config_layer_source.rs:
		// 22-27 at rust-v0.164.0), so the seat's -c false can lose; only the
		// effective value counts.
		{"a legacy managed layer turns the update check on", "0.165.0", hooks("trusted"), noRequirements,
			`{"id":4,"result":{"config":{"check_for_update_on_startup":true},"origins":{"check_for_update_on_startup":{"name":{"type":"legacyManagedConfigTomlFromFile","file":"/etc/codex/managed_config.toml"},"version":"sha256:ab"}}}}`,
			wakeStartupKindUpdate, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, config, real, marker := newCodexProperModeHarness(t)
			trusted := "[projects.\"" + real + "\"]\ntrust_level = \"trusted\"\n"
			writeCodexConfigForTest(t, config, trusted)
			byCwd := map[string]string{"": fmt.Sprintf(tc.hooks, real)}
			args := []string{"-c", "check_for_update_on_startup=false"}
			switch {
			case tc.cdTopLevel:
				// /var is a top-level symlink to /private/var on macOS.
				base, err := os.MkdirTemp("/var/tmp", "amq-cd-")
				if err != nil {
					t.Skip("no /var/tmp here")
				}
				t.Cleanup(func() { _ = os.RemoveAll(base) })
				logical := filepath.Join(base, "c")
				if err := os.MkdirAll(filepath.Join(logical, ".git"), 0o700); err != nil {
					t.Fatal(err)
				}
				canonical, err := filepath.EvalSymlinks(logical)
				if err != nil {
					t.Fatal(err)
				}
				if canonical == logical {
					t.Skip("/var is not a symlink here")
				}
				trusted = "[projects.\"" + logical + "\"]\ntrust_level = \"trusted\"\n[projects.\"" + canonical + "\"]\ntrust_level = \"trusted\"\n"
				writeCodexConfigForTest(t, config, trusted)
				byCwd[""] = fmt.Sprintf(tc.hooks, canonical)
				byCwd[logical] = fmt.Sprintf(tc.linkHooks, logical)
				args = append(args, "-C", logical)
			case tc.linkHooks != "":
				link := filepath.Join(t.TempDir(), "link")
				if err := os.Symlink(real, link); err != nil {
					t.Fatal(err)
				}
				t.Chdir(link)
				trusted += "[projects.\"" + link + "\"]\ntrust_level = \"trusted\"\n"
				writeCodexConfigForTest(t, config, trusted)
				byCwd[link] = fmt.Sprintf(tc.linkHooks, link)
			}
			bin := fakeCodexForTest(t, filepath.Dir(config), tc.version, byCwd, tc.requirements, tc.config)
			if tc.kind == wakeStartupKindUpdate {
				// Update-marker cases need a newer cache; otherwise the cache itself rules out the prompt.
				cache := fmt.Sprintf(`{"latest_version":"0.180.0","last_checked_at":%q,"dismissed_version":null}`, time.Now().UTC().Format(time.RFC3339))
				if err := os.WriteFile(filepath.Join(filepath.Dir(config), codexVersionFile), []byte(cache), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := syncStartupDialogMarker(h.root, "codex", bin, args, false); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(marker)
			if tc.kind == "" {
				if !os.IsNotExist(err) {
					t.Fatalf("Startup marker %q, %v; want none for a clear start", raw, err)
				}
				return
			}
			var got wakeDialogMarker
			if err != nil || json.Unmarshal(raw, &got) != nil || got.Kind != tc.kind {
				t.Fatalf("Startup marker %q, %v; want kind %s", raw, err, tc.kind)
			}
		})
	}
}

// Bead agent-message-queue-uue (live check on codex-cli 0.164.0, finding
// 1): Codex wrote the folder's trust record while its "Hooks need review"
// screen was still on screen. A 0.164 marker stays held after the trust
// record is written.
func TestCodex164MarkerIsNotReleasedByTheTrustRecord(t *testing.T) {
	h, config, real, marker := newCodexProperModeHarness(t)
	reply := fmt.Sprintf(`{"id":2,"result":{"data":[{"cwd":%q,"hooks":[%s],"warnings":[],"errors":[]}]}}`, real, codexHookForTest("trusted"))
	bin := fakeCodexForTest(t, filepath.Dir(config), "0.164.0", map[string]string{"": reply}, `{"id":3,"result":{"requirements":null}}`, "")
	if err := syncStartupDialogMarker(h.root, "codex", bin, []string{"-c", "check_for_update_on_startup=false"}, false); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(marker)
	var got wakeDialogMarker
	if err != nil || json.Unmarshal(raw, &got) != nil || got.Kind != "" {
		t.Fatalf("Startup marker %q, %v; want the legacy trust kind for an untrusted 0.164 checkout", raw, err)
	}
	release := codexStartupHoldRelease(got)
	if !strings.Contains(release, "trust the folder") || strings.Contains(release, "outside a git checkout") || strings.Contains(release, ";") {
		t.Fatalf("in-git pending-trust release advice = %q", release)
	}
	if err := os.Chtimes(marker, h.now, h.now); err != nil {
		t.Fatal(err)
	}
	trusted := "[projects.\"" + real + "\"]\ntrust_level = \"trusted\"\n"
	writeCodexConfigForTest(t, config, trusted)
	h.send("a", format.PriorityUrgent)
	h.advance(wakeDialogRecheck)
	h.scan(h.cfg)
	if len(h.injected) != 0 {
		t.Fatalf("typed %q after the trust record, while Codex may review hooks", h.injected)
	}
}

func emptyCodexHooksForTest() map[string]string {
	return map[string]string{"": `{"id":2,"result":{"data":[]}}`}
}

// fakeCodexForTest writes a codex that reports version and answers
// hooks/list, configRequirements/read and config/read on a stdio
// app-server with the given reply lines (hooks by the requested cwd, ""
// for any other), plus a version cache in codexHome
// that names 0.164.0 as the latest release, checked now. An empty config
// answers as Codex 0.164 does for a seat whose -c
// check_for_update_on_startup=false is in effect.
func fakeCodexForTest(t *testing.T, codexHome, version string, hooks map[string]string, requirements, config string) string {
	t.Helper()
	cache := fmt.Sprintf(`{"latest_version":"0.164.0","last_checked_at":%q,"dismissed_version":null}`, time.Now().UTC().Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(codexHome, codexVersionFile), []byte(cache), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if config == "" {
		config = `{"id":4,"result":{"config":{"check_for_update_on_startup":false},"origins":{"check_for_update_on_startup":{"name":{"type":"sessionFlags"},"version":"sha256:ab"}}}}`
	}
	configFile := filepath.Join(dir, "config.json")
	if err := os.WriteFile(configFile, []byte(config+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// One case per named cwd, before the case for any other hooks/list.
	var hooksCases []string
	for cwd, reply := range hooks {
		file := filepath.Join(dir, fmt.Sprintf("hooks%d.json", len(hooksCases)))
		if err := os.WriteFile(file, []byte(reply+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		pattern := `*'"method":"hooks/list"'*`
		if cwd != "" {
			pattern = `*'"cwds":["` + cwd + `"]'*`
		}
		hooksCases = append(hooksCases, "    "+pattern+") cat '"+file+"' ;;\n")
	}
	slices.SortFunc(hooksCases, func(a, b string) int { return strings.Compare(a, b) })
	requirementsFile := filepath.Join(dir, "requirements.json")
	if err := os.WriteFile(requirementsFile, []byte(requirements+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = --version ]; then printf 'codex-cli " + version + "\\n'; exit 0; fi\n" +
		"while IFS= read -r line; do\n" +
		"  case \"$line\" in\n" +
		"    *'\"method\":\"initialize\"'*) printf '{\"id\":1,\"result\":{\"userAgent\":\"fake\"}}\\n' ;;\n" +
		strings.Join(hooksCases, "") +
		"    *'\"method\":\"configRequirements/read\"'*) cat '" + requirementsFile + "' ;;\n" +
		"    *'\"method\":\"config/read\"'*) cat '" + configFile + "' ;;\n" +
		"  esac\n" +
		"done\n"
	bin := filepath.Join(dir, "codex")
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

// codexHookForTest is one hooks/list entry in the shape Codex 0.164 sends
// (app-server-protocol v2 HookMetadata). A managed hook comes from a
// system requirements layer.
func codexHookForTest(trust string) string {
	source, managed := `"sourcePath":"/home/u/.codex/hooks.json","source":"user"`, "false"
	if trust == "managed" {
		source, managed = `"sourcePath":"/etc/codex/requirements.toml","source":"system"`, "true"
	}
	return `{"key":"/home/u/.codex/hooks.json:user_prompt_submit:0:0","eventName":"userPromptSubmit","matcher":null,"timeoutSec":5,` +
		`"statusMessage":null,"additionalContextLimit":null,` + source + `,"pluginId":null,` +
		`"displayOrder":0,"enabled":true,"isManaged":` + managed + `,"currentHash":"sha256:ab","trustStatus":"` + trust + `","handlerType":"command",` +
		`"command":"true","async":false}`
}

// syncStartupMarkerForTest exercises the trust decision and marker IO with
// the independent update decision already known safe. Update uncertainty
// is covered through the full producer by the unknown-version test.
func syncStartupMarkerForTest(t *testing.T, root string, args []string) {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	harness, dir, trust := startupTrustDialog("/usr/local/bin/codex", args, wd)
	marker, hold := startupDialogMarkerDecision(harness, dir, trust, true)
	if err := syncStartupDialogMarkerState(root, "codex", marker, hold); err != nil {
		t.Fatal(err)
	}
}

// newCodexTrustDialogHarness returns a wake harness for a Codex agent in a
// fresh git checkout, with the dialog sources reading the agent's marker,
// plus the Codex config.toml path, the checkout's real path, and the
// marker path.
func newCodexTrustDialogHarness(t *testing.T) (h *wakeHoldHarness, config, real, marker string) {
	t.Helper()
	h = newWakeHoldHarness(t, wakeHoldPolicy{})
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	project := secureTempDirForTest(t)
	if err := os.Mkdir(filepath.Join(project, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	real, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	agentDir, err := openWakeAgentDir(h.root, "codex")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = agentDir.Close() })
	h.cfg.dialogSource = wakeDialogSourceInDir(agentDir, "codex")
	h.cfg.startupTrustRelease = wakeStartupTrustReleaseInDir(agentDir)
	return h, filepath.Join(codexHome, "config.toml"), real, filepath.Join(fsq.AgentBase(h.root, "codex"), wakeDialogFileName)
}

// newCodexProperModeHarness is newCodexTrustDialogHarness with the AMQ
// Codex dialog hook installed and trusted in its CODEX_HOME, so Codex
// startup holds apply (dialogGuardEnabled). Its tests write config.toml
// through writeCodexConfigForTest, which keeps that trust.
func newCodexProperModeHarness(t *testing.T) (h *wakeHoldHarness, config, real, marker string) {
	t.Helper()
	h, config, real, marker = newCodexTrustDialogHarness(t)
	installTrustedCodexDialogHookForTest(t)
	return h, config, real, marker
}

// installTrustedCodexDialogHookForTest installs the AMQ Codex dialog hook in
// $CODEX_HOME/hooks.json and trusts it in config.toml, as /hooks does.
func installTrustedCodexDialogHookForTest(t *testing.T) {
	t.Helper()
	codexRequirementsPath = filepath.Join(t.TempDir(), "requirements.toml")
	t.Cleanup(func() { codexRequirementsPath = "/etc/codex/requirements.toml" })
	bin := filepath.Join(t.TempDir(), "amq")
	if err := os.WriteFile(bin, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := codexDialogStore()
	if err != nil {
		t.Fatal(err)
	}
	path, err := codexHooksPath()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hookfile.InstallCommandHooksAt(path, codexDialogHooks(bin, store)); err != nil {
		t.Fatal(err)
	}
	writeCodexConfigForTest(t, filepath.Join(filepath.Dir(path), "config.toml"), "")
	if !dialogGuardEnabled("codex") {
		t.Fatal("setup: the installed Codex dialog hook is not trusted")
	}
}

// writeCodexConfigForTest writes body as $CODEX_HOME/config.toml, followed
// by the trust of every AMQ dialog hook entry in $CODEX_HOME/hooks.json.
func writeCodexConfigForTest(t *testing.T, config, body string) {
	t.Helper()
	path, err := codexHooksPath()
	if err != nil {
		t.Fatal(err)
	}
	entries, err := readCodexHookEntries(path)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString(body)
	for event, list := range entries {
		for _, entry := range list {
			fmt.Fprintf(&b, "[hooks.state.%q]\ntrusted_hash = %q\n", entry.key(path, event), entry.hash(event))
		}
	}
	if err := os.WriteFile(config, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

// #1180 review: coop exec wrote or removed the Startup marker before
// prepareCoopWakeLock refused a launch for another live owner, so a refused
// launch from a trusted directory cleared the running owner's trust hold.
func TestRefusedCoopLaunchKeepsTheLiveOwnersStartupMarker(t *testing.T) {
	clearSendMailboxTestEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	project := secureTempDirForTest(t)
	real, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	trusted := `{"projects":{"` + real + `":{"hasTrustDialogAccepted":true}}}`
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(trusted), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	root := secureTempDirForTest(t)
	// The test process is running and is no amq wake: a live owner coop
	// exec must not touch.
	writeWakeLockExactForTest(t, root, "claude", wakeLock{PID: os.Getpid(), Root: canonicalWakeRoot(root), Agent: "claude"})
	marker := filepath.Join(fsq.AgentBase(root, "claude"), wakeDialogFileName)
	owners := []byte(`{"schema":1,"event":"Startup","harness":"claude","cwd":"/elsewhere","opened_at":"x"}` + "\n")
	if err := os.WriteFile(marker, owners, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = stubCoopExecSentinel(t)

	if err := runCoopExec([]string{"--root", root, "--me", "claude", "-y", "claude"}); err == nil {
		t.Fatal("coop exec started beside a live wake owner")
	}
	if got, err := os.ReadFile(marker); err != nil || string(got) != string(owners) {
		t.Fatalf("live owner's Startup marker = %q, %v; want it unchanged", got, err)
	}
}

// #1180 review: coop exec wrote the Startup marker only after its wake was
// ready, so a message that arrived in between was typed into the terminal,
// waited there, and answered the trust dialog when the harness started.
// The wake now admits no input until coop exec releases its startup hold,
// which it does after the marker is in place.
func TestCoopWakeTypesNothingBeforeTheStartupHoldIsReleased(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	childEnd, hold, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hold.Close() })
	fd, err := unix.Dup(int(childEnd.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	_ = childEnd.Close()
	released := adoptWakeStartupHoldForTest(t, hold, fd)
	agentDir, err := openWakeAgentDir(h.root, "codex")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = agentDir.Close() })
	h.cfg.dialogSource = withWakeStartupHold(wakeDialogSourceInDir(agentDir, "codex"), released)

	h.send("a", format.PriorityUrgent)
	h.scan(h.cfg)
	if len(h.injected) != 0 {
		t.Fatalf("typed %q before coop exec released the startup hold", h.injected)
	}
	_ = hold.Close()
	<-released
	h.advance(wakeDialogRecheck)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("full doorbells after the startup hold was released = %d, want 1", got)
	}
}

// Review finding: guarded Codex advice named rollout metadata while only its prompt hook could release the hold.
func TestCodexStartupHoldReleaseMatchesEvidence(t *testing.T) {
	for _, test := range []struct {
		name    string
		rollout bool
		want    string
		reject  string
	}{
		{name: "prompt_hook", want: "Codex dialog hook", reject: "session_meta"},
		{name: "rollout", rollout: true, want: "session_meta", reject: "Codex dialog hook"},
	} {
		t.Run(test.name, func(t *testing.T) {
			release := codexStartupHoldRelease(wakeDialogMarker{
				Harness: "codex", Kind: wakeStartupKindReview, Cwd: "/work", RolloutEvidence: test.rollout,
			})
			if !strings.Contains(release, test.want) || strings.Contains(release, test.reject) {
				t.Fatalf("release advice = %q, want %q without %q", release, test.want, test.reject)
			}
		})
	}
}

// Lead ruling on #1180: a trust hold that never closes (for example a Codex
// directory kept untrusted) must be visible: amq wake check reports it, its
// age, and what releases it. Such a hold exists only with the Codex dialog
// hook installed and trusted.
func TestWakeCheckReportsAnOpenTrustHold(t *testing.T) {
	clearSendMailboxTestEnv(t)
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	installTrustedCodexDialogHookForTest(t)
	root := secureTempDirForTest(t)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(fsq.AgentBase(root, "codex"), wakeDialogFileName)
	raw := `{"schema":1,"event":"Startup","harness":"codex","cwd":"/work","opened_at":"x"}` + "\n"
	if err := os.WriteFile(marker, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	opened := time.Now().Add(-11 * time.Minute)
	if err := os.Chtimes(marker, opened, opened); err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error {
		return runWake([]string{"check", "--me", "codex", "--root", root, "--json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		StartupHold *wakeStartupHoldStatus `json:"startup_hold"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("wake check JSON %q: %v", out, err)
	}
	hold := result.StartupHold
	if hold == nil || hold.Harness != "codex" || hold.Dir != "/work" || hold.AgeSeconds < 600 ||
		!strings.Contains(hold.Release, "the Codex dialog hook releases it at the first prompt") ||
		!strings.Contains(hold.Remedy, "amq wake install-dialog-hook --harness codex") || strings.Contains(hold.Remedy, "120 seconds") {
		t.Fatalf("startup hold = %#v", hold)
	}

	// W1 review (Pro finding 1): a recorded trust does not release a Codex
	// Startup marker, so wake check still reports it.
	project := secureTempDirForTest(t)
	if err := os.Mkdir(filepath.Join(project, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	trusted := "[projects.\"" + real + "\"]\ntrust_level = \"trusted\"\n"
	writeCodexConfigForTest(t, filepath.Join(codexHome, "config.toml"), trusted)
	accepted := `{"schema":1,"event":"Startup","harness":"codex","cwd":"` + real + `","opened_at":"x"}` + "\n"
	if err := os.WriteFile(marker, []byte(accepted), 0o600); err != nil {
		t.Fatal(err)
	}
	if hold := inspectWakeHolds(root, "codex", time.Now(), recipientHoldView).startup; hold == nil {
		t.Fatal("no startup hold reported after the shared trust record changed")
	}
	// Review of the wake dialog entries (D8): a Claude Code dialog that
	// opened over the Startup marker made it the legacy entry of the
	// directory, and wake check no longer reported the hold.
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(marker, 0o700); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(marker, wakeDialogLegacyEntry)
	if err := os.WriteFile(legacy, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(legacy, opened, opened); err != nil {
		t.Fatal(err)
	}
	if hold := inspectWakeHolds(root, "codex", time.Now(), recipientHoldView).startup; hold == nil || hold.Harness != "codex" || hold.AgeSeconds < 600 {
		t.Fatalf("startup hold in the legacy entry = %#v", hold)
	}
	if _, ok := codexStartupHoldHint(root, "codex"); !ok {
		t.Fatal("no Codex trust hold hint for the legacy entry")
	}
}

// #1180 review: a wake restart or self-upgrade during the trust dialog
// exec'd a successor without the startup hold, which then typed into the
// dialog. The restart passes the hold on; the successor holds until coop
// exec releases it.
func TestWakeRestartKeepsAPendingStartupHold(t *testing.T) {
	childEnd, hold, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hold.Close() })
	fd, err := unix.Dup(int(childEnd.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	_ = childEnd.Close()
	adoptWakeStartupHoldForTest(t, hold, fd)
	successorEnv := carryWakeStartupHold(nil)
	var value string
	for _, entry := range successorEnv {
		if v, found := strings.CutPrefix(entry, envWakeStartupHold+"="); found {
			value = v
		}
	}
	if value == "" {
		t.Fatalf("restart env %q carries no startup hold", successorEnv)
	}
	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
	if err != nil || flags&unix.FD_CLOEXEC != 0 {
		t.Fatalf("startup hold fd flags = %#x, %v; it would close at the restart exec", flags, err)
	}
	// After exec the successor alone owns the carried descriptor. In this one
	// process it adopts a duplicate, so each adopted file closes its own.
	carried, err := strconv.Atoi(value)
	if err != nil || carried != fd {
		t.Fatalf("restart env carries startup hold %q, want fd %d", value, fd)
	}
	successorFD, err := unix.Dup(carried)
	if err != nil {
		t.Fatal(err)
	}
	released := adoptWakeStartupHoldForTest(t, hold, successorFD)
	select {
	case <-released:
		t.Fatal("successor released the hold before coop exec did")
	case <-time.After(50 * time.Millisecond):
	}
	_ = hold.Close()
	<-released
}

// adoptWakeStartupHoldForTest adopts fd as a wake's startup hold and, once
// hold is closed and the wake saw the release, closes the adopted file.
// A CI run failed TestCoopWakeAllModesInstallExactOwnerSupervisor with
// "stat .wake.lifecycle.lock: bad file descriptor": the restart test had
// adopted one fd number into two files, and the second finalizer closed
// that number after a later test reused it for its lock. Each adoption here
// owns its own descriptor and closes it exactly once.
func adoptWakeStartupHoldForTest(t *testing.T, hold *os.File, fd int) <-chan struct{} {
	t.Helper()
	t.Setenv(envWakeStartupHold, strconv.Itoa(fd))
	released, err := wakeStartupHoldFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	adopted := wakeStartupHoldFile
	t.Cleanup(func() {
		_ = hold.Close()
		<-released
		_ = adopted.Close()
		wakeStartupHoldFile = nil
	})
	return released
}

// #1190 review: a remover read the marker, compared it, then unlinked
// whatever was there, so a writer that replaced the marker in between lost
// its hold. Replacement and conditional removal now share one lock.
func TestMarkerReplacedDuringARemovalSurvives(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, "agy"); err != nil {
		t.Fatal(err)
	}
	agentDir, err := openWakeAgentDir(root, "agy")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = agentDir.Close() })
	marker := filepath.Join(fsq.AgentBase(root, "agy"), wakeDialogFileName)
	if err := os.WriteFile(marker, []byte("mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	newer := []byte(`{"schema":1,"event":"PermissionRequest","opened_at":"x"}` + "\n")
	replaced := make(chan struct{})
	err = agentDir.withFD(func(dirfd int) error {
		return removeWakeDialogMarkerIf(dirfd, agentDir, func(current []byte) bool {
			// Another writer replaces the marker between the compare and
			// the unlink.
			go func() {
				defer close(replaced)
				_ = agentDir.withFD(func(dirfd int) error {
					return replaceWakeDialogMarkerAt(dirfd, agentDir, newer)
				})
			}()
			select {
			case <-replaced:
			case <-time.After(200 * time.Millisecond):
			}
			return string(current) == "mine\n"
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	<-replaced
	if got, err := os.ReadFile(marker); err != nil || string(got) != string(newer) {
		t.Fatalf("marker after a replacement during removal = %q, %v; want the newer marker", got, err)
	}
}

// post-release review v0.113.2 finding S2: the startup probe of a recorded
// resume discovered the backend through `codex features list` with its own
// 60 s budget and no process-group kill, so a native child of the npm
// launcher that kept stdout open held coop exec, and the wake's startup
// hold, until that child exited. The probe's one deadline now covers
// discovery, and the child is killed.
func TestCodexStartupProbeKillsAFeaturesChildThatHoldsStdout(t *testing.T) {
	for _, key := range []string{"CODEX_EXEC_SERVER_URL", "OPENAI_FEDERATION_RULE_ID", "OPENAI_IDENTITY_TOKEN_FILE"} {
		if value, set := os.LookupEnv(key); set {
			t.Cleanup(func() { _ = os.Setenv(key, value) })
			_ = os.Unsetenv(key)
		}
	}
	t.Setenv("CODEX_HOME", t.TempDir())
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	script := "#!/bin/sh\nif [ \"$1\" = features ]; then sleep 60 & echo $! > '" + pidFile + "'; exit 0; fi\nexit 1\n"
	bin := filepath.Join(dir, "codex")
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	childPID := func() int {
		raw, err := os.ReadFile(pidFile)
		if err != nil {
			return 0
		}
		pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
		return pid
	}
	t.Cleanup(func() {
		if pid := childPID(); pid > 0 {
			_ = unix.Kill(pid, unix.SIGKILL)
		}
	})
	wd := t.TempDir()
	done := make(chan codexStartupProbe, 1)
	go func() {
		done <- probeCodexStartup(bin, []string{"resume", "01a165af-5f6d-7270-bb60-671490b46ea1"}, wd, wd, true)
	}()
	select {
	case got := <-done:
		if got != (codexStartupProbe{}) {
			t.Fatalf("probe = %+v, want nothing proven", got)
		}
	case <-time.After(codexHooksProbeTimeout + 2*time.Second):
		t.Fatal("the startup probe waited on a features child that kept stdout open")
	}
	pid := childPID()
	if pid <= 0 {
		t.Fatal("the fake codex recorded no features child")
	}
	// init reaps the killed orphan shortly after the kill.
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		err := unix.Kill(pid, 0)
		if errors.Is(err, unix.ESRCH) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the features child %d survived the probe: %v", pid, err)
		}
	}
}

// Pre-merge review of fix/wake-holds-0113 (Pro finding 4): Codex asks which
// directory to resume a thread in when its recorded cwd differs from the
// launch directory, and Enter picks one. With no choice set, coop exec sets
// the current mode; a recorded seat gets -C, which keeps it on the daemon.
func TestCodexResumeLaunchKeepsTheLaunchDirectory(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	const thread = "01a165af-5f6d-7270-bb60-671490b46ea1"
	for _, tc := range []struct {
		recorded bool
		want     []string
	}{
		{false, []string{"-c", `tui.resume_cwd="current"`, "resume", thread}},
		{true, []string{"-C", "/work/repo", "resume", thread}},
	} {
		if got := pinCodexResumeLaunchDir("/usr/local/bin/codex", []string{"resume", thread}, "/work/repo", tc.recorded, ""); !slices.Equal(got, tc.want) {
			t.Fatalf("recorded=%v resume args = %q, want %q", tc.recorded, got, tc.want)
		}
	}
}

// Pre-merge review of fix/wake-holds-0113 (lead's ruling on the daemon
// hold): a recorded resume runs its hooks in the Codex daemon, so no prompt
// hook of this launch could release its Startup marker, and the hold never
// ended. A resume whose screen may show now runs its own app-server for this
// launch, and the marker names this launch's process.
func TestCodexResumeWithAStartupScreenLaunchesEmbedded(t *testing.T) {
	_, config, real, _ := newCodexProperModeHarness(t)
	untrusted := "[projects.\"" + real + "\"]\ntrust_level = \"untrusted\"\n"
	writeCodexConfigForTest(t, config, untrusted)
	args := []string{"resume", "01a165af-5f6d-7270-bb60-671490b46ea1"}
	env := []string{"AM_ME=codex", "AM_ROOT=/q"}
	decision, err := decideCodexLaunch("/usr/local/bin/codex", args, env, real, coopNamedChoice{}, "", codexResumeFromAppServer)
	if err != nil {
		t.Fatal(err)
	}
	if !decision.hold || !decision.embeddedOnly || decision.marker.Launch == nil || decision.marker.Launch.PID != os.Getpid() {
		t.Fatalf("decision = %+v, want an embedded launch whose marker names this process", decision)
	}
	final := pinCodexShellIdentity("/usr/local/bin/codex", args, env, !decision.embeddedOnly)
	if !strings.Contains(strings.Join(final, " "), "shell_environment_policy") {
		t.Fatalf("embedded resume args = %q, want the identity overrides", final)
	}
}

// W1 review (Pro finding 4, Codex reproducer): with tui.resume_cwd
// "session" Codex resumes in the thread's own directory, but the startup
// check read trust and hooks for the launch directory and declared it
// clear.
func TestCodexSessionResumeHoldsWithoutItsDirectoryEvidence(t *testing.T) {
	_, config, launchDir, _ := newCodexProperModeHarness(t)
	trusted := fmt.Sprintf("[projects.%q]\ntrust_level = \"trusted\"\n", launchDir)
	writeCodexConfigForTest(t, config, trusted)
	session := `{"id":4,"result":{"config":{"check_for_update_on_startup":false,"tui":{"resume_cwd":"session"}}}}`
	bin := fakeCodexForTest(t, filepath.Dir(config), "0.164.0", map[string]string{
		"": `{"id":2,"result":{"data":[{"cwd":"` + launchDir + `","hooks":[]}]}}`,
	}, `{"id":3,"result":{"requirements":null}}`, session)
	marker, hold := startupDialogMarkerFor(bin, []string{"-c", "check_for_update_on_startup=false", "resume", "01a165af-5f6d-7270-bb60-671490b46ea1"}, launchDir, false, nil)
	if !hold || marker.Kind != wakeStartupKindResumeDir {
		t.Fatalf("session resume decision = %+v, %v; want a resume_dir hold", marker, hold)
	}
}

// W1 review (Pro finding 6): the resume default was inserted over a
// project or system tui.resume_cwd that only Codex's effective config/read
// shows. A setting there, or a config/read that fails, keeps the args.
func TestCodexResumeDefaultFollowsTheEffectiveConfig(t *testing.T) {
	_, config, launchDir, _ := newCodexTrustDialogHarness(t)
	const thread = "01a165af-5f6d-7270-bb60-671490b46ea1"
	for _, tc := range []struct {
		name, config, want string
	}{
		{"project layer sets session", `{"id":4,"result":{"config":{"tui":{"resume_cwd":"session"}}}}`, "session"},
		{"config/read fails", `{"id":4,"error":{"code":-32603,"message":"boom"}}`, "unknown"},
		{"unset", `{"id":4,"result":{"config":{"tui":{}}}}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := fakeCodexForTest(t, filepath.Dir(config), "0.164.0", map[string]string{"": `{"id":2,"result":{"data":[]}}`},
				`{"id":3,"result":{"requirements":null}}`, tc.config)
			args := []string{"resume", thread}
			choice, _ := codexEffectiveResumeCwd(bin, args, launchDir, false)
			if choice != tc.want {
				t.Fatalf("effective resume mode = %q, want %q", choice, tc.want)
			}
			pinned := pinCodexResumeLaunchDir(bin, args, launchDir, false, choice)
			if (tc.want == "") == slices.Equal(pinned, args) {
				t.Fatalf("resume args = %q for mode %q", pinned, choice)
			}
		})
	}
}

// W1 review (Pro finding 1, Codex reproducer): Codex applies -c overrides in
// order and the last wins, but AMQ read the first tui.resume_cwd and missed
// a later "session". The mode comes from the probe's config/read.
func TestCodexLastResumeOverrideKeepsTheStartupHold(t *testing.T) {
	_, config, dir, _ := newCodexProperModeHarness(t)
	writeCodexConfigForTest(t, config, fmt.Sprintf("[projects.%q]\ntrust_level = \"trusted\"\n", dir))
	bin := fakeCodexForTest(t, filepath.Dir(config), "0.164.0", map[string]string{
		"": `{"id":2,"result":{"data":[{"cwd":"` + dir + `","hooks":[]}]}}`,
	}, `{"id":3,"result":{"requirements":null}}`,
		`{"id":4,"result":{"config":{"check_for_update_on_startup":false,"tui":{"resume_cwd":"session"}}}}`)
	args := []string{"-c", `tui.resume_cwd="current"`, "-c", `tui.resume_cwd="session"`, "resume", "01a165af-5f6d-7270-bb60-671490b46ea1"}
	if marker, held := startupDialogMarkerFor(bin, args, dir, false, nil); !held {
		t.Fatalf("a later session choice was ignored, startup declared clear: %+v", marker)
	}
}

// W1 review (Pro finding 2): an image-prefixed fork read as "not a resume",
// so the resume-directory guard was skipped. -i takes values up to the next
// option, and arguments AMQ cannot classify keep the hold.
func TestCodexImagePrefixedForkKeepsTheResumeGuard(t *testing.T) {
	const thread = "01a165af-5f6d-7270-bb60-671490b46ea1"
	if at, known := codexResumeOrFork([]string{"-i", "screenshot.png", "--no-daemon", "fork", thread}); !known || at != 3 {
		t.Fatalf("image-prefixed fork = %d, %v; want index 3, known", at, known)
	}
	// Native 0.164 also consumes values after an inline image argument.
	if at, known := codexResumeOrFork([]string{"--image=first.png", "second.png", "--no-daemon", "fork", thread}); !known || at != 3 {
		t.Fatalf("inline image-prefixed fork = %d, %v; want index 3, known", at, known)
	}
	if _, known := codexResumeOrFork([]string{"--unknown-option", "value", "fork", thread}); known {
		t.Fatal("an unknown option read as known grammar")
	}
}

// A Cursor startup hold names the hooks that release it, not a trust
// record Cursor never writes (audit 2026-11-10).
func TestWakeStartupHoldNamesCursorRelease(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, "cursor"); err != nil {
		t.Fatal(err)
	}
	raw := `{"schema":1,"event":"Startup","harness":"cursor","cwd":"/work","opened_at":"x"}` + "\n"
	if err := os.WriteFile(filepath.Join(fsq.AgentBase(root, "cursor"), wakeDialogFileName), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	hold := inspectWakeHolds(root, "cursor", time.Now(), recipientHoldView).startup
	if hold == nil || !strings.Contains(hold.Release, "sessionStart hook") || strings.Contains(hold.Release, "trusts the directory") {
		t.Fatalf("cursor startup hold = %#v", hold)
	}
}

// The startup-hold review found the sender was told to drain another seat,
// and the reported opening time could disagree with the wake's clock.
func TestLocalSenderSeesHeldStartup(t *testing.T) {
	root := initFollowUpRootForTest(t)
	t.Setenv("HOME", t.TempDir())
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := installCursorDialogHook(bin, false); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	start := now.Add(-12 * time.Minute).UTC().Truncate(time.Second)
	wantWarning := "bob has not reported that it started (12 min); no doorbell rings until it does. Its owner can see how to recover it: amq wake check --me bob"
	path := filepath.Join(fsq.AgentBase(root, "bob"), wakeDialogFileName)
	if err := os.WriteFile(path, []byte(`{"schema":1,"event":"Startup","harness":"cursor","cwd":"/work","opened_at":"2020-01-01T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, start, start); err != nil {
		t.Fatal(err)
	}
	t.Run("wake check", func(t *testing.T) {
		line, err := captureStdout(t, func() error {
			return runWakeCheck([]string{"--root", root, "--me", "bob", "--json"})
		})
		if err != nil {
			t.Fatal(err)
		}
		var result wakeCheckResult
		if err := json.Unmarshal([]byte(line), &result); err != nil {
			t.Fatal(err)
		}
		hold := result.StartupHold
		if hold == nil || hold.OpenedAt != start.Format(time.RFC3339) ||
			!strings.Contains(hold.Remedy, "amq wake install-dialog-hook --harness cursor to install the hooks.") ||
			!strings.HasSuffix(hold.Remedy, wakeDrainRemedy(root, "bob").String()) {
			t.Fatalf("owner startup diagnostic = %+v", hold)
		}
	})
	// A Claude hook can promote the single-file Startup marker to legacy.json
	// while it adds a separate permission entry. Its age and meaning survive.
	if err := runWakeDialog([]string{"--root", root, "--me", "bob", "open"}, strings.NewReader(`{"hook_event_name":"PermissionRequest","session_id":"abc","tool_name":"Read"}`)); err != nil {
		t.Fatal(err)
	}
	t.Run("promoted marker", func(t *testing.T) {
		if _, err := os.Stat(filepath.Join(path, wakeDialogLegacyEntry)); err != nil {
			t.Fatal(err)
		}
		out, err := captureStdout(t, func() error {
			return runWakeCheck([]string{"--root", root, "--me", "bob"})
		})
		if err != nil || !strings.Contains(out, "bob has not reported that it started (12 min)") {
			t.Fatalf("missing promoted Startup remedy: %v, %s", err, out)
		}
	})
	t.Run("send", func(t *testing.T) {
		out, err := captureStdout(t, func() error {
			return runSend([]string{"--root", root, "--me", "alice", "--to", "bob", "--body", "Please review", "--json"})
		})
		if err != nil {
			t.Fatal(err)
		}
		var sent struct {
			Held []string `json:"held"`
		}
		if err := json.Unmarshal([]byte(out), &sent); err != nil || len(sent.Held) != 1 || sent.Held[0] != wantWarning {
			t.Fatalf("missing Startup warning: %s", out)
		}
		if msg := soleDeliveredMessage(t, root, "bob"); msg.Body != "Please review\n" {
			t.Fatalf("delivered body = %q", msg.Body)
		}
	})
	t.Run("follow-up", func(t *testing.T) {
		timer := armFollowUpForTest(t, root, "alice", "bob", start, time.Minute)
		if err := promoteFollowUpsAtPath(root, "alice", now); err != nil {
			t.Fatal(err)
		}
		notice := soleDeliveredMessage(t, root, "alice")
		if notice.Header.ID != timer.NoticeID || !strings.Contains(notice.Header.Subject, "bob has not reported that it started") ||
			!strings.Contains(notice.Body, wantWarning) || strings.Contains(notice.Body, "amq drain") {
			t.Fatalf("follow-up warning: %q, %q", notice.Header.Subject, notice.Body)
		}
	})
}
