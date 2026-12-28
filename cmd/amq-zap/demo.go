package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

const (
	demoUsage     = "usage: amq-zap demo USER@HOST"
	demoOwnerFile = ".amq-zap-demo-owner"
)

type demoFailure struct {
	step string
	next string
	err  error
}

func (e *demoFailure) Error() string { return e.step + ": " + e.err.Error() }

func demoFail(step, next string, err error) error {
	return &demoFailure{step: step, next: next, err: err}
}

type demoCommandError struct {
	name   string
	output string
	err    error
}

func (e *demoCommandError) Error() string {
	text := strings.TrimSpace(e.output)
	if text == "" {
		return e.name + ": " + e.err.Error()
	}
	return e.name + ": " + e.err.Error() + ": " + text
}

type demoRun struct {
	target string
	ssh    []string
	dial   []string

	id       string
	env      string
	localID  string
	remoteID string

	localBase     string
	localProject  string
	localRoot     string
	localWork     string
	remoteBase    string
	remoteProj    string
	remoteRoot    string
	remoteWork    string
	localAMQHome  string
	remoteAMQHome string

	localAMQ         string
	localBridge      string
	localZap         string
	remoteAMQ        string
	remoteBridge     string
	remoteZap        string
	remoteServiceBin string

	localCreated  bool
	remoteCreated bool
	localInfo     os.FileInfo

	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
}

func runDemo(args []string) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Println(demoUsage)
		fmt.Println("Move a new disposable project to another computer and back, verify it, and remove it.")
		return 0
	}
	if len(args) != 1 || !validDemoTarget(args[0]) {
		fmt.Fprintln(os.Stderr, demoUsage)
		return 2
	}
	if err := validateDemoContext(os.Environ()); err != nil {
		fmt.Fprintln(os.Stderr, "FAIL: agent context:", err)
		fmt.Fprintln(os.Stderr, "Next: run amq-zap demo from an unpinned terminal outside an agent session")
		return 6
	}
	d := &demoRun{
		target: args[0],
		ssh:    []string{"ssh", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "--", args[0]},
		stdin:  os.Stdin,
		stdout: os.Stdout,
		stderr: os.Stderr,
	}
	err := d.run()
	cleanupErr := d.cleanup()
	if err != nil {
		fmt.Fprintln(os.Stderr, "FAIL:", err)
		var failure *demoFailure
		if errors.As(err, &failure) {
			fmt.Fprintln(os.Stderr, "Next:", failure.next)
		} else {
			fmt.Fprintln(os.Stderr, "Next: correct the named error, then rerun amq-zap demo", d.target)
		}
		if cleanupErr != nil {
			fmt.Fprintln(os.Stderr, "Cleanup:", cleanupErr)
		}
		return 6
	}
	if cleanupErr != nil {
		fmt.Fprintln(os.Stderr, "FAIL: cleanup:", cleanupErr)
		fmt.Fprintln(os.Stderr, "Next: remove only the generated demo directories named above, then rerun amq-zap demo", d.target)
		return 6
	}
	if _, err := fmt.Fprintln(d.stdout, "PASS: the project moved there and back; both edits and the answer returned; the changed closed copy was refused; all demo files were removed."); err != nil {
		fmt.Fprintln(os.Stderr, "FAIL: write result:", err)
		fmt.Fprintln(os.Stderr, "Next: check terminal output, then rerun amq-zap demo", d.target)
		return 6
	}
	return 0
}

func validDemoTarget(target string) bool {
	if strings.Count(target, "@") != 1 || strings.HasPrefix(target, "-") {
		return false
	}
	user, host, _ := strings.Cut(target, "@")
	if user == "" || host == "" || strings.HasPrefix(user, "-") || strings.HasPrefix(host, "-") {
		return false
	}
	return !strings.ContainsFunc(target, func(r rune) bool {
		return unicode.IsControl(r) || unicode.IsSpace(r)
	})
}

func validateDemoContext(environment []string) error {
	for _, name := range []string{"AM_ME", sessionpin.EnvRoot, sessionpin.EnvRootID, sessionpin.EnvBaseRoot, sessionpin.EnvBaseRootID, sessionpin.EnvSession, "AMQ_GLOBAL_ROOT", "AMQ_REMOTE_BINDING"} {
		prefix := name + "="
		for i := len(environment) - 1; i >= 0; i-- {
			if strings.HasPrefix(environment[i], prefix) && strings.TrimSpace(strings.TrimPrefix(environment[i], prefix)) != "" {
				return fmt.Errorf("inherited AMQ pin %s", name)
			}
		}
	}
	if sessionguard.InAgentEnvironment(environment) {
		return errors.New("inherited agent-session marker")
	}
	return nil
}

func (d *demoRun) run() error {
	if err := d.preflight(); err != nil {
		return err
	}
	if err := d.makeProject(); err != nil {
		return err
	}
	if err := d.pair(); err != nil {
		return err
	}
	if err := d.exchange(); err != nil {
		return err
	}
	return nil
}

func (d *demoRun) preflight() error {
	var err error
	d.localAMQ, err = exec.LookPath("amq")
	if err != nil {
		return demoFail("local installation", "install AMQ, then rerun the demo", err)
	}
	d.localBridge, err = exec.LookPath("amq-bridge")
	if err != nil {
		return demoFail("local installation", "install amq-bridge, then rerun the demo", err)
	}
	d.localZap, err = os.Executable()
	if err != nil {
		return demoFail("local installation", "run an installed amq-zap binary, then rerun the demo", err)
	}
	localVersion, err := d.local("", nil, d.localAMQ, "--version")
	if err != nil {
		return demoFail("local installation", "repair amq, then rerun the demo", err)
	}
	if err := d.checkRemoteContext(); err != nil {
		return demoFail("remote agent context", "use an SSH account without AMQ pins or agent-session markers, then rerun the demo", err)
	}
	d.remoteAMQ, err = d.findRemote("amq")
	if err != nil {
		return demoFail("remote installation", "install AMQ on "+d.target+" and make non-interactive SSH work", err)
	}
	d.remoteBridge, err = d.findRemote("amq-bridge")
	if err != nil {
		return demoFail("remote installation", "install amq-bridge on "+d.target, err)
	}
	d.remoteZap, err = d.findRemote("amq-zap")
	if err != nil {
		return demoFail("remote installation", "install amq-zap on "+d.target, err)
	}
	remoteVersion, err := d.remote(nil, d.remoteAMQ, "--version")
	if err != nil {
		return demoFail("remote installation", "repair amq on "+d.target, err)
	}
	if strings.TrimSpace(localVersion) != strings.TrimSpace(remoteVersion) {
		return demoFail("release check", "install the same AMQ release on both computers, then rerun the demo", fmt.Errorf("different amq versions: local %q, remote %q", strings.TrimSpace(localVersion), strings.TrimSpace(remoteVersion)))
	}
	remoteZapVersion, err := d.remote(nil, d.remoteZap, "--version")
	if err != nil || strings.TrimSpace(remoteZapVersion) != zapVersionText() {
		return demoFail("release check", "install the same amq-zap release on both computers, then rerun the demo", fmt.Errorf("local %q, remote %q: %v", zapVersionText(), strings.TrimSpace(remoteZapVersion), err))
	}
	localBridgeVersion, err := d.local("", nil, d.localBridge, "version")
	if err != nil {
		return demoFail("release check", "repair amq-bridge, then rerun the demo", err)
	}
	remoteBridgeVersion, err := d.remote(nil, d.remoteBridge, "version")
	if err != nil || strings.TrimSpace(localBridgeVersion) != strings.TrimSpace(remoteBridgeVersion) {
		return demoFail("release check", "install the same amq-bridge release on both computers, then rerun the demo", fmt.Errorf("local %q, remote %q: %v", strings.TrimSpace(localBridgeVersion), strings.TrimSpace(remoteBridgeVersion), err))
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return demoFail("local paths", "set HOME, then rerun the demo", err)
	}
	d.dial = append([]string{"env", "HOME=" + home}, d.ssh...)
	remoteHome, err := d.remoteCommand(nil, `printf %s "$HOME"`)
	if err != nil || !path.IsAbs(remoteHome) || path.Clean(remoteHome) != remoteHome || remoteHome == "/" || strings.ContainsAny(remoteHome, "\r\n\x00") {
		return demoFail("remote paths", "give the SSH account a valid home directory", fmt.Errorf("invalid remote home %q: %v", remoteHome, err))
	}
	token, err := zapRandomID()
	if err != nil {
		return demoFail("demo name", "retry the demo", err)
	}
	d.id = "zap-demo-" + token[:12]
	d.env = "zap" + token[:12]
	d.localID = d.env + "-a"
	d.remoteID = d.env + "-b"
	d.localBase = filepath.Join(home, d.id)
	d.remoteBase = path.Join(remoteHome, d.id)
	d.localProject = filepath.Join(d.localBase, "project")
	d.remoteProj = path.Join(d.remoteBase, "project")
	d.localRoot = filepath.Join(d.localProject, ".agent-mail")
	d.remoteRoot = path.Join(d.remoteProj, ".agent-mail")
	d.localWork = filepath.Join(d.localProject, "trees", "app")
	d.remoteWork = path.Join(d.remoteProj, "trees", "app")
	d.localAMQHome = filepath.Join(d.localBase, "home")
	d.remoteAMQHome = path.Join(d.remoteBase, "home")
	d.remoteServiceBin = path.Join(d.remoteBase, "bin", "amq-bridge")

	pathCheck := bridge.DialConfig{Root: d.localRoot, Peer: d.remoteID, RemoteRoot: d.remoteBase, RemoteBin: d.remoteServiceBin,
		Argv: []string{d.localBridge}, Timeout: time.Second, Interval: time.Second}
	if err := pathCheck.Validate(); err != nil {
		return demoFail("remote paths", "use a remote home and binary paths accepted by the bridge dial rule", err)
	}
	for _, binary := range []string{d.remoteAMQ, d.remoteBridge, d.remoteZap} {
		pathCheck.RemoteBin = binary
		if err := pathCheck.Validate(); err != nil {
			return demoFail("remote paths", "use remote binary paths accepted by the bridge dial rule", err)
		}
	}

	if _, err := os.Lstat(d.localBase); err == nil {
		return demoFail("name check", "rerun the demo to generate a new name", fmt.Errorf("refusing existing path %s", d.localBase))
	} else if !os.IsNotExist(err) {
		return demoFail("name check", "check the generated local path, then rerun the demo", err)
	}
	exists, err := d.remoteCommand(nil, "if [ -e "+hookfile.ShellQuote(d.remoteBase)+" ] || [ -L "+hookfile.ShellQuote(d.remoteBase)+" ]; then printf exists; fi")
	if err != nil {
		return demoFail("name check", "check SSH and the generated remote path, then rerun the demo", err)
	}
	if exists != "" {
		return demoFail("name check", "rerun the demo to generate a new name", fmt.Errorf("refusing existing remote path %s", d.remoteBase))
	}
	if _, err := fmt.Fprintf(d.stdout, "Demo: %s\nLocal: %s\nRemote: %s\n", d.id, d.localBase, d.target+":"+d.remoteBase); err != nil {
		return demoFail("write progress", "check terminal output, then rerun the demo", err)
	}
	if _, err := fmt.Fprintln(d.stdout, "ok   both computers run", strings.TrimSpace(localVersion)); err != nil {
		return demoFail("write progress", "check terminal output, then rerun the demo", err)
	}
	return nil
}

func (d *demoRun) checkRemoteContext() error {
	names := []string{"AM_ME", sessionpin.EnvRoot, sessionpin.EnvRootID, sessionpin.EnvBaseRoot, sessionpin.EnvBaseRootID, sessionpin.EnvSession, "AMQ_GLOBAL_ROOT", "AMQ_REMOTE_BINDING"}
	names = append(names, sessionguard.AgentSessionMarkers()...)
	var command strings.Builder
	for _, name := range names {
		fmt.Fprintf(&command, "[ -z \"${%s-}\" ] || printf '%%s\\n' %s;", name, hookfile.ShellQuote(name))
	}
	out, err := d.remoteCommand(nil, command.String())
	if err != nil {
		return err
	}
	if out != "" {
		return fmt.Errorf("remote pins or markers: %s", strings.TrimSpace(out))
	}
	return nil
}

func (d *demoRun) findRemote(name string) (string, error) {
	out, err := d.remoteCommand(nil, "command -v "+hookfile.ShellQuote(name))
	if err != nil {
		return "", err
	}
	out = strings.TrimSpace(out)
	if !path.IsAbs(out) || strings.ContainsAny(out, "\r\n\x00") {
		return "", fmt.Errorf("%s resolved to invalid path %q", name, out)
	}
	return out, nil
}

func (d *demoRun) makeProject() error {
	if err := os.Mkdir(d.localBase, 0o700); err != nil {
		return demoFail("create local demo", "rerun the demo with a new generated name", err)
	}
	d.localCreated = true
	info, err := os.Lstat(d.localBase)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return demoFail("create local demo", "inspect the generated local directory before removing it", fmt.Errorf("invalid local directory identity: %v", err))
	}
	d.localInfo = info
	if err := os.WriteFile(filepath.Join(d.localBase, demoOwnerFile), []byte(d.id+"\n"), 0o600); err != nil {
		return demoFail("create local demo", "check the generated ownership marker, then remove only the named demo directory", err)
	}
	if err := os.MkdirAll(filepath.Join(d.localProject, ".amq"), 0o700); err != nil {
		return demoFail("create local demo", "check local permissions, then rerun the demo", err)
	}
	manifest := fmt.Sprintf("{\"version\":1,\"env\":%q,\"root\":\".agent-mail\",\"sessions\":[],\"repositories\":[{\"id\":\"app\",\"anchor\":\".\",\"worktrees\":[\"trees/app\"]}],\"seats\":[\"boss\",\"user\",\"worker\"],\"tracker\":{\"kind\":\"none\",\"remote\":\"\"}}\n", d.env)
	files := map[string]string{
		".amqrc":        "{\"root\":\".agent-mail\"}\n",
		".gitignore":    ".agent-mail/\ntrees/\n",
		"README.md":     "line 1\n",
		".amq/zap.json": manifest,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(d.localProject, name), []byte(body), 0o600); err != nil {
			return demoFail("create local demo", "check local permissions, then rerun the demo", err)
		}
	}
	commands := [][]string{
		{"git", "init", "-q", "-b", "main", d.localProject},
		{"git", "-C", d.localProject, "add", "-A"},
		{"git", "-C", d.localProject, "-c", "user.name=amq-zap-demo", "-c", "user.email=amq-zap-demo@example.invalid", "commit", "-qm", "start"},
		{"git", "-C", d.localProject, "worktree", "add", "-q", "-b", d.env + "-work", d.localWork},
		{"git", "-C", d.localProject, "bundle", "create", filepath.Join(d.localBase, "start.bundle"), "main"},
	}
	for _, command := range commands {
		if _, err := d.local("", nil, command[0], command[1:]...); err != nil {
			return demoFail("create local Git project", "install Git and check local Git configuration, then rerun the demo", err)
		}
	}

	if _, err := d.remote(nil, "mkdir", "-m", "700", d.remoteBase); err != nil {
		return demoFail("create remote demo", "rerun the demo with a new generated name", err)
	}
	d.remoteCreated = true
	identity, err := d.remoteCommand(nil, remoteIdentityCommand(d.remoteBase))
	identity = strings.TrimSpace(identity)
	if err != nil || identity == "" || strings.ContainsAny(identity, "\r\n") {
		return demoFail("create remote demo", "inspect the generated remote directory before removing it", fmt.Errorf("invalid remote directory identity %q: %v", identity, err))
	}
	if err := d.remoteWritePrivate(path.Join(d.remoteBase, demoOwnerFile), d.id+"\n"+identity+"\n"); err != nil {
		return demoFail("create remote demo", "check the generated ownership marker, then remove only the named demo directory", err)
	}
	bundle, err := os.ReadFile(filepath.Join(d.localBase, "start.bundle"))
	if err != nil {
		return demoFail("copy project", "check the local demo bundle, then rerun the demo", err)
	}
	if _, err := d.remoteCommand(bytes.NewReader(bundle), "cat > "+hookfile.ShellQuote(path.Join(d.remoteBase, "start.bundle"))); err != nil {
		return demoFail("copy project", "check SSH and remote disk space, then rerun the demo", err)
	}
	for _, command := range [][]string{
		{"git", "clone", "-q", "-b", "main", path.Join(d.remoteBase, "start.bundle"), d.remoteProj},
		{"mkdir", "-p", "-m", "700", path.Join(d.remoteProj, "trees"), d.remoteRoot},
	} {
		if _, err := d.remote(nil, command[0], command[1:]...); err != nil {
			return demoFail("create remote Git project", "install Git on "+d.target+" and check its configuration", err)
		}
	}
	if err := os.MkdirAll(d.localAMQHome, 0o700); err != nil {
		return demoFail("isolate local registration", "check local permissions, then rerun the demo", err)
	}
	if _, err := d.remote(nil, "mkdir", "-p", "-m", "700", d.remoteAMQHome, path.Dir(d.remoteServiceBin)); err != nil {
		return demoFail("isolate remote registration", "check remote permissions, then rerun the demo", err)
	}
	for name, target := range map[string]string{"amq-bridge": d.remoteBridge, "amq-zap": d.remoteZap} {
		wrapper := "#!/bin/sh\nHOME=" + hookfile.ShellQuote(d.remoteAMQHome) + "\nexport HOME\nexec " + hookfile.ShellQuote(target) + " \"$@\"\n"
		wrapperPath := path.Join(path.Dir(d.remoteServiceBin), name)
		if err := d.remoteWritePrivate(wrapperPath, wrapper); err != nil {
			return demoFail("isolate remote service", "check remote permissions, then rerun the demo", err)
		}
		if _, err := d.remote(nil, "chmod", "700", wrapperPath); err != nil {
			return demoFail("isolate remote service", "check remote permissions, then rerun the demo", err)
		}
	}
	if _, err := d.local("", nil, d.localAMQ, "init", "--root", d.localRoot, "--agents", "boss,worker"); err != nil {
		return demoFail("initialize local queue", "check the local AMQ installation, then rerun the demo", err)
	}
	if _, err := fmt.Fprintln(d.stdout, "ok   created a new project and queue on both computers"); err != nil {
		return demoFail("write progress", "check terminal output, then rerun the demo", err)
	}
	return nil
}

func (d *demoRun) pair() error {
	for _, local := range []bool{true, false} {
		root, id, bridge := d.remoteRoot, d.remoteID, d.remoteBridge
		if local {
			root, id, bridge = d.localRoot, d.localID, d.localBridge
		}
		var err error
		if local {
			err = os.MkdirAll(filepath.Join(root, "bridge"), 0o700)
			if err == nil {
				err = os.WriteFile(filepath.Join(root, "bridge", "host-id"), []byte(id+"\n"), 0o600)
			}
			if err == nil {
				_, err = d.local("", nil, bridge, "identity", "init", "--root", root)
			}
		} else {
			_, err = d.remote(nil, "mkdir", "-p", "-m", "700", path.Join(root, "bridge"))
			if err == nil {
				err = d.remoteWritePrivate(path.Join(root, "bridge", "host-id"), id+"\n")
			}
			if err == nil {
				_, err = d.remote(nil, bridge, "identity", "init", "--root", root)
			}
		}
		if err != nil {
			return demoFail("bridge identity", "check both AMQ installations, then rerun the demo", err)
		}
	}
	fingerprint, err := d.remote(nil, d.remoteBridge, "peer", "line", "--root", d.remoteRoot, "--fingerprint")
	if err != nil {
		return demoFail("read remote fingerprint", "check amq-bridge on "+d.target, err)
	}
	if _, err := fmt.Fprintf(d.stdout, "Second computer fingerprint, read there:\n%s\nCompare it with the remote fingerprint below, then answer the pairing prompt.\n", strings.TrimSpace(fingerprint)); err != nil {
		return demoFail("write fingerprint", "check terminal output, then rerun the demo", err)
	}
	dial := []string{"--remote-root", d.remoteRoot, "--remote-bin", d.remoteServiceBin, "--"}
	dial = append(dial, d.dial...)
	pairArgs := []string{d.localBridge, "peer", "pair", "--root", d.localRoot, "--dial", d.remoteID, "--allow-in", "worker", "--remote-allow-in", "worker"}
	pairArgs = append(pairArgs, dial...)
	cmd := exec.CommandContext(zapCommandContext(), pairArgs[0], pairArgs[1:]...)
	cmd.Env = append(os.Environ(), "HOME="+d.localAMQHome)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = d.stdin, d.stdout, d.stderr
	if err := cmd.Run(); err != nil {
		return demoFail("pairing", "compare the independently read fingerprint, answer y only if it matches, then rerun the demo", err)
	}
	dialSet := []string{d.localBridge, "dial", "set", "--root", d.localRoot, "--peer", d.remoteID}
	dialSet = append(dialSet, dial...)
	if _, err := d.local("", nil, dialSet[0], dialSet[1:]...); err != nil {
		return demoFail("save pairing", "check the bridge pairing, then rerun the demo", err)
	}
	for _, local := range []bool{true, false} {
		root, workspace, control, peer := d.remoteRoot, d.remoteProj, path.Join(d.remoteBase, "control"), d.localID
		if local {
			root, workspace, control, peer = d.localRoot, d.localProject, filepath.Join(d.localBase, "control"), d.remoteID
		}
		args := []string{"slot", "add", d.env, "--root", root, "--workspace", workspace, "--control", control, "--peer", peer}
		var err error
		if local {
			if err = os.MkdirAll(control, 0o700); err == nil {
				_, err = d.local(d.localProject, nil, d.localZap, args...)
			}
		} else {
			if _, err = d.remote(nil, "mkdir", "-p", "-m", "700", control); err == nil {
				_, err = d.remote(nil, d.remoteZap, args...)
			}
		}
		if err != nil {
			return demoFail("register demo", "check both slot configurations, then rerun the demo", err)
		}
	}
	if _, err := fmt.Fprintln(d.stdout, "ok   paired the computers and registered only the demo slots"); err != nil {
		return demoFail("write progress", "check terminal output, then rerun the demo", err)
	}
	return nil
}

type demoSendResult struct {
	ID     string `json:"id"`
	Outbox struct {
		Written bool `json:"written"`
	} `json:"outbox"`
}

type demoMessage struct {
	Header struct {
		ID     string   `json:"id"`
		From   string   `json:"from"`
		Kind   string   `json:"kind"`
		Thread string   `json:"thread"`
		Refs   []string `json:"refs"`
	} `json:"header"`
	Body string `json:"body"`
}

func (d *demoRun) exchange() error {
	if err := appendFile(filepath.Join(d.localWork, "README.md"), "edit here\n"); err != nil {
		return demoFail("make local edit", "check the demo worktree, then rerun the demo", err)
	}
	if err := os.WriteFile(filepath.Join(d.localWork, "new.txt"), []byte("new file\n"), 0o600); err != nil {
		return demoFail("make local edit", "check the demo worktree, then rerun the demo", err)
	}
	question := "Answer this on the second computer."
	sent, err := d.send(true, "boss", "worker", "question", "unread question", question)
	if err != nil || sent.ID == "" || !sent.Outbox.Written {
		return demoFail("send unread question", "check the demo queue, then rerun the demo", fmt.Errorf("send result %+v: %v", sent, err))
	}
	if err := d.handoff(true); err != nil {
		return demoFail("prepare move", "check the demo seats, then rerun the demo", err)
	}
	if out, err := d.move("push"); err != nil {
		return demoFail("push", "read the transfer error, then rerun the demo", err)
	} else {
		if _, err := fmt.Fprint(d.stdout, out); err != nil {
			return demoFail("write progress", "check terminal output, then rerun the demo", err)
		}
	}
	first := "line 1\nedit here\n"
	remoteFiles, err := d.remote(nil, "cat", path.Join(d.remoteWork, "README.md"), path.Join(d.remoteWork, "new.txt"))
	if err != nil || remoteFiles != first+"new file\n" {
		return demoFail("verify push", "check the transferred files, then rerun the demo", fmt.Errorf("remote content %q: %v", remoteFiles, err))
	}
	if err := d.checkOpenEdits(false); err != nil {
		return demoFail("verify push", "check that the transferred edits are still uncommitted", err)
	}
	if err := d.checkState(false, "open", ""); err != nil {
		return demoFail("verify push", "check the remote slot, then rerun the demo", err)
	}
	if err := d.checkState(true, "closed", "surrendered"); err != nil {
		return demoFail("verify push", "check the closed local slot, then rerun the demo", err)
	}
	if err := d.requireUnread(false, "worker", sent.ID); err != nil {
		return demoFail("verify unread question", "check the moved mailbox, then rerun the demo", err)
	}
	if _, err := fmt.Fprintln(d.stdout, "ok   open edits and the unread question moved to the second computer"); err != nil {
		return demoFail("write progress", "check terminal output, then rerun the demo", err)
	}

	msg, err := d.read(false, "worker", sent.ID)
	if err != nil || msg.Header.ID != sent.ID || msg.Header.From != "boss" || msg.Header.Kind != "question" || strings.TrimSpace(msg.Body) != question {
		return demoFail("read remote question", "check the moved message, then rerun the demo", fmt.Errorf("message %+v: %v", msg, err))
	}
	answer := "answered on the second computer"
	reply, err := d.reply(false, "worker", sent.ID, answer)
	if err != nil || reply.ID == "" || !reply.Outbox.Written {
		return demoFail("answer remote question", "check the remote mailbox, then rerun the demo", fmt.Errorf("reply result %+v: %v", reply, err))
	}
	if _, err := d.remote(strings.NewReader("edit there\n"), "tee", "-a", path.Join(d.remoteWork, "README.md")); err != nil {
		return demoFail("make remote edit", "check the remote worktree, then rerun the demo", err)
	}
	if err := d.handoff(false); err != nil {
		return demoFail("prepare return", "check the remote demo seats, then rerun the demo", err)
	}

	if err := appendFile(filepath.Join(d.localWork, "README.md"), "edit in the closed copy\n"); err != nil {
		return demoFail("change closed copy", "check the local worktree, then rerun the demo", err)
	}
	out, pullErr := d.move("pull")
	if pullErr == nil || !strings.Contains(pullErr.Error(), "PARKED_DIVERGED") {
		return demoFail("closed-copy refusal", "inspect why a changed closed copy was not refused by name", fmt.Errorf("output %q, error %v", out, pullErr))
	}
	if err := d.checkState(true, "closed", "surrendered"); err != nil {
		return demoFail("closed-copy refusal", "check the local slot, then rerun the demo", err)
	}
	if err := d.checkState(false, "open", ""); err != nil {
		return demoFail("closed-copy refusal", "check the remote slot, then rerun the demo", err)
	}
	if _, err := fmt.Fprintln(d.stdout, "ok   PARKED_DIVERGED refused the changed closed copy; neither side moved"); err != nil {
		return demoFail("write progress", "check terminal output, then rerun the demo", err)
	}
	if err := os.WriteFile(filepath.Join(d.localWork, "README.md"), []byte(first), 0o600); err != nil {
		return demoFail("restore closed copy", "check the local worktree, then rerun the demo", err)
	}
	if out, err := d.move("pull"); err != nil {
		return demoFail("pull", "read the transfer error, then rerun the demo", err)
	} else {
		if _, err := fmt.Fprint(d.stdout, out); err != nil {
			return demoFail("write progress", "check terminal output, then rerun the demo", err)
		}
	}
	second := first + "edit there\n"
	localFiles, err := os.ReadFile(filepath.Join(d.localWork, "README.md"))
	if err != nil || string(localFiles) != second {
		return demoFail("verify pull", "check the returned edit, then rerun the demo", fmt.Errorf("local content %q: %v", localFiles, err))
	}
	localNew, err := os.ReadFile(filepath.Join(d.localWork, "new.txt"))
	if err != nil || string(localNew) != "new file\n" {
		return demoFail("verify pull", "check the returned untracked file bytes, then rerun the demo", fmt.Errorf("new.txt content %q: %v", localNew, err))
	}
	if err := d.checkOpenEdits(true); err != nil {
		return demoFail("verify pull", "check that the returned edits are still uncommitted", err)
	}
	if err := d.requireUnread(true, "boss", reply.ID); err != nil {
		return demoFail("verify returned answer", "check the returned mailbox, then rerun the demo", err)
	}
	result, err := d.read(true, "boss", reply.ID)
	if err != nil || result.Header.Kind != "answer" || result.Header.From != "worker" || strings.TrimSpace(result.Body) != answer || result.Header.Thread != msg.Header.Thread || !slices.Contains(result.Header.Refs, sent.ID) {
		return demoFail("verify returned answer", "check the answer lineage, then rerun the demo", fmt.Errorf("answer %+v: %v", result, err))
	}
	if err := d.checkState(true, "open", ""); err != nil {
		return demoFail("verify pull", "check the local slot, then rerun the demo", err)
	}
	if err := d.checkState(false, "closed", "surrendered"); err != nil {
		return demoFail("verify pull", "check the closed remote slot, then rerun the demo", err)
	}
	if _, err := fmt.Fprintln(d.stdout, "ok   the remote edit and exact threaded answer returned; the original copy is open"); err != nil {
		return demoFail("write progress", "check terminal output, then rerun the demo", err)
	}
	return nil
}

func (d *demoRun) send(local bool, me, to, kind, subject, body string) (demoSendResult, error) {
	args := []string{"send", "--root", d.localRoot, "--me", me, "--to", to, "--kind", kind, "--notify", "passive", "--subject", subject, "--body", body, "--json"}
	var out string
	var err error
	if local {
		out, err = d.local("", nil, d.localAMQ, args...)
	} else {
		args[2] = d.remoteRoot
		out, err = d.remote(nil, d.remoteAMQ, args...)
	}
	var result demoSendResult
	if err == nil {
		err = json.Unmarshal([]byte(out), &result)
	}
	return result, err
}

func (d *demoRun) reply(local bool, me, id, body string) (demoSendResult, error) {
	args := []string{"reply", "--root", d.localRoot, "--me", me, "--id", id, "--kind", "answer", "--notify", "passive", "--body", body, "--json"}
	var out string
	var err error
	if local {
		out, err = d.local("", nil, d.localAMQ, args...)
	} else {
		args[2] = d.remoteRoot
		out, err = d.remote(nil, d.remoteAMQ, args...)
	}
	var result demoSendResult
	if err == nil {
		err = json.Unmarshal([]byte(out), &result)
	}
	return result, err
}

func (d *demoRun) requireUnread(local bool, me, id string) error {
	args := []string{"list", "--root", d.localRoot, "--me", me, "--new", "--json"}
	var out string
	var err error
	if local {
		out, err = d.local("", nil, d.localAMQ, args...)
	} else {
		args[2] = d.remoteRoot
		out, err = d.remote(nil, d.remoteAMQ, args...)
	}
	if err != nil {
		return err
	}
	var rows []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		return err
	}
	count := 0
	for _, row := range rows {
		if row.ID == id {
			count++
		}
	}
	if count != 1 {
		return fmt.Errorf("message %s appears %d times in unread mail", id, count)
	}
	return nil
}

func (d *demoRun) read(local bool, me, id string) (demoMessage, error) {
	args := []string{"read", "--root", d.localRoot, "--me", me, "--id", id, "--json"}
	var out string
	var err error
	if local {
		out, err = d.local("", nil, d.localAMQ, args...)
	} else {
		args[2] = d.remoteRoot
		out, err = d.remote(nil, d.remoteAMQ, args...)
	}
	var result demoMessage
	if err == nil {
		err = json.Unmarshal([]byte(out), &result)
	}
	return result, err
}

func (d *demoRun) handoff(local bool) error {
	for _, me := range []string{"boss", "user", "worker"} {
		args := []string{"send", "--root", d.localRoot, "--me", me, "--to", me, "--allow-self", "--kind", "status", "--notify", "passive", "--labels", "zap-handoff", "--subject", "handoff", "--body", "Continue the saved demo work after the transfer."}
		var err error
		if local {
			_, err = d.local("", nil, d.localAMQ, args...)
		} else {
			args[2] = d.remoteRoot
			_, err = d.remote(nil, d.remoteAMQ, args...)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (d *demoRun) checkOpenEdits(local bool) error {
	args := []string{"-C", d.localWork, "status", "--porcelain", "--", "README.md", "new.txt"}
	var out string
	var err error
	if local {
		out, err = d.local("", nil, "git", args...)
	} else {
		args[1] = d.remoteWork
		out, err = d.remote(nil, "git", args...)
	}
	if err != nil {
		return err
	}
	const want = " M README.md\n?? new.txt\n"
	if out != want {
		return fmt.Errorf("git status %q, want uncommitted and untracked edits %q", out, want)
	}
	return nil
}

func (d *demoRun) checkState(local bool, state, reason string) error {
	var out string
	var err error
	if local {
		out, err = d.local("", nil, d.localZap, "status", "--root", d.localRoot, "--json")
	} else {
		out, err = d.remote(nil, d.remoteZap, "status", "--root", d.remoteRoot, "--json")
	}
	if err != nil {
		return err
	}
	var result struct {
		Gate struct {
			State  string `json:"state"`
			Reason string `json:"reason"`
		} `json:"gate"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		return err
	}
	if result.Gate.State != state || result.Gate.Reason != reason {
		return fmt.Errorf("gate state %q reason %q, want state %q reason %q", result.Gate.State, result.Gate.Reason, state, reason)
	}
	return nil
}

func (d *demoRun) move(operation string) (string, error) {
	oldHome, hadHome := os.LookupEnv("HOME")
	if err := os.Setenv("HOME", d.localAMQHome); err != nil {
		return "", err
	}
	defer func() {
		if hadHome {
			_ = os.Setenv("HOME", oldHome)
		} else {
			_ = os.Unsetenv("HOME")
		}
	}()
	if operation == "push" {
		view, err := pushTransfer(zapCommandContext(), d.env, d.remoteID, nil)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("transfer %s to %s: %s, epoch %d\n", view.Tx, d.remoteID, view.Phase, view.Epoch), nil
	}
	peer, err := xferv3.ParseHost(d.remoteID)
	if err != nil {
		return "", err
	}
	view, err := pullTransfer(zapCommandContext(), d.env, peer)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("transfer %s from %s: %s, epoch %d\n", view.Tx, d.remoteID, view.Phase, view.Epoch), nil
}

func (d *demoRun) local(dir string, stdin io.Reader, name string, args ...string) (string, error) {
	if name == "git" {
		args = d.gitArgs(true, args)
	}
	cmd := exec.CommandContext(zapCommandContext(), name, args...)
	cmd.Dir = dir
	cmd.Stdin = stdin
	if name == "git" {
		cmd.Env = workspace.StableGitEnvironment(os.Environ())
	}
	if d.localAMQHome != "" && (name == d.localAMQ || name == d.localZap || name == d.localBridge) {
		cmd.Env = append(os.Environ(), "HOME="+d.localAMQHome)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err != nil {
		return stdout.String(), &demoCommandError{name: name, output: stdout.String() + stderr.String(), err: err}
	}
	return stdout.String(), nil
}

func (d *demoRun) remote(stdin io.Reader, name string, args ...string) (string, error) {
	parts := []string{}
	if name == "git" {
		args = d.gitArgs(false, args)
		parts = append(parts, "env")
		for _, variable := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR", "GIT_NAMESPACE", "GIT_EXEC_PATH", "GIT_TEMPLATE_DIR", "GIT_CONFIG", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT", "GIT_SSH", "GIT_SSH_COMMAND", "GIT_PROXY_COMMAND", "GIT_ASKPASS", "SSH_ASKPASS"} {
			parts = append(parts, "-u", variable)
		}
		parts = append(parts, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_ATTR_NOSYSTEM=1", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
	}
	if d.remoteAMQHome != "" && (name == d.remoteAMQ || name == d.remoteZap || name == d.remoteBridge) {
		parts = append(parts, "env", "HOME="+hookfile.ShellQuote(d.remoteAMQHome))
	}
	parts = append(parts, hookfile.ShellQuote(name))
	for _, arg := range args {
		parts = append(parts, hookfile.ShellQuote(arg))
	}
	return d.remoteCommand(stdin, strings.Join(parts, " "))
}

func (d *demoRun) gitArgs(local bool, args []string) []string {
	base := d.remoteBase
	if local {
		base = d.localBase
	}
	prefix := []string{
		"-c", "core.hooksPath=" + path.Join(base, "empty-hooks"),
		"-c", "commit.gpgSign=false",
		"-c", "tag.gpgSign=false",
		"-c", "init.templateDir=" + path.Join(base, "empty-template"),
	}
	return append(prefix, args...)
}

func remoteIdentityCommand(name string) string {
	quoted := hookfile.ShellQuote(name)
	return "stat -c '%d:%i' -- " + quoted + " 2>/dev/null || stat -f '%d:%i' -- " + quoted
}

func (d *demoRun) remoteWritePrivate(name, body string) error {
	_, err := d.remoteCommand(nil, "umask 077; set -C; printf '%s' "+hookfile.ShellQuote(body)+" > "+hookfile.ShellQuote(name))
	return err
}

func (d *demoRun) remoteCommand(stdin io.Reader, command string) (string, error) {
	args := append([]string{}, d.ssh[1:]...)
	args = append(args, command)
	cmd := exec.CommandContext(zapCommandContext(), d.ssh[0], args...)
	cmd.Stdin = stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err != nil {
		return stdout.String(), &demoCommandError{name: "ssh " + d.target, output: stdout.String() + stderr.String(), err: err}
	}
	return stdout.String(), nil
}

func (d *demoRun) cleanup() error {
	var errs []error
	if d.remoteCreated {
		base := hookfile.ShellQuote(d.remoteBase)
		marker := hookfile.ShellQuote(path.Join(d.remoteBase, demoOwnerFile))
		command := "if [ ! -e " + base + " ] && [ ! -L " + base + " ]; then exit 0; fi; " +
			"if [ -L " + base + " ] || [ ! -d " + base + " ]; then printf 'replaced remote demo directory\\n' >&2; exit 1; fi; " +
			"actual_identity=$(" + remoteIdentityCommand(d.remoteBase) + ") || { printf 'missing remote directory identity\\n' >&2; exit 1; }; " +
			"[ -n \"$actual_identity\" ] || { printf 'empty remote directory identity\\n' >&2; exit 1; }; " +
			"if [ ! -f " + marker + " ] || [ -L " + marker + " ]; then printf 'remote ownership marker is not a regular file\\n' >&2; exit 1; fi; " +
			"actual_marker=$(cat -- " + marker + ") || { printf 'missing remote ownership marker\\n' >&2; exit 1; }; " +
			"expected_marker=$(printf '%s\\n%s' " + hookfile.ShellQuote(d.id) + " \"$actual_identity\") || exit 1; " +
			"[ \"$actual_marker\" = \"$expected_marker\" ] || { printf 'remote directory identity or ownership marker mismatch\\n' >&2; exit 1; }; " +
			"for entry in " + base + "/* " + base + "/.[!.]* " + base + "/..?*; do " +
			"[ -e \"$entry\" ] || [ -L \"$entry\" ] || continue; " +
			"case \"${entry##*/}\" in " + demoOwnerFile + "|bin|control|home|project|start.bundle) ;; *) printf 'unexpected remote top-level file\\n' >&2; exit 1;; esac; done; " +
			"rm -rf -- " + base
		if _, err := d.remoteCommand(nil, command); err != nil {
			errs = append(errs, fmt.Errorf("remove remote %s without replacing unknown files: %w", d.remoteBase, err))
		}
	}
	if d.localCreated {
		if err := d.cleanupLocal(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (d *demoRun) cleanupLocal() error {
	info, err := os.Lstat(d.localBase)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect local %s before cleanup: %w", d.localBase, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || d.localInfo == nil || !os.SameFile(d.localInfo, info) {
		return fmt.Errorf("refusing replaced local demo directory %s", d.localBase)
	}
	markerName := filepath.Join(d.localBase, demoOwnerFile)
	markerInfo, err := os.Lstat(markerName)
	if err != nil || !markerInfo.Mode().IsRegular() {
		return fmt.Errorf("refusing local demo directory %s without a regular ownership marker: %v", d.localBase, err)
	}
	marker, err := os.ReadFile(markerName)
	if err != nil || string(marker) != d.id+"\n" {
		return fmt.Errorf("refusing local demo directory %s with uncertain ownership: %v", d.localBase, err)
	}
	entries, err := os.ReadDir(d.localBase)
	if err != nil {
		return fmt.Errorf("inspect local demo top level %s: %w", d.localBase, err)
	}
	for _, entry := range entries {
		switch entry.Name() {
		case demoOwnerFile, "bin", "control", "home", "project", "start.bundle":
		default:
			return fmt.Errorf("refusing local demo directory %s with unexpected top-level file %q", d.localBase, entry.Name())
		}
	}
	if err := os.RemoveAll(d.localBase); err != nil {
		return fmt.Errorf("remove local %s: %w", d.localBase, err)
	}
	return nil
}

func appendFile(name, text string) error {
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(file, text); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}
