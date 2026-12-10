package launch

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

func TestTmuxConsultantPaneReceivesTypedInput(t *testing.T) {
	if ci := os.Getenv("CI"); ci != "1" && ci != "true" {
		t.Skip("CI-only tmux consultant typed-input proof")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	testenv.LeaveCallerTmux(t)
	tmuxTmp, err := os.MkdirTemp("/tmp", "amqc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmuxTmp) })
	t.Setenv("TMUX_TMPDIR", tmuxTmp)
	project := t.TempDir()
	root := tmuxTestRoot(t, "collab-lead", "collab-consultant", "collab-1", "collab-2")
	backend := NewTmuxBackend("tmux")
	backend.socketName = fmt.Sprintf("amq-consultant-%d-%d", os.Getpid(), time.Now().UnixNano())
	t.Cleanup(func() { stopTmuxTestServer(t, backend) })

	marker := filepath.Join(t.TempDir(), "consultant-input")
	writeSeat := func(handle, body string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), handle)
		if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	lead := writeSeat("lead", "#!/bin/sh\nexec /bin/sleep 60\n")
	consultant := writeSeat("consultant", "#!/bin/sh\nIFS= read -r line\nprintf '%s\\n' \"$line\" > "+shellQuote(marker)+"\nexec /bin/sleep 60\n")
	coder := writeSeat("coder", "#!/bin/sh\nexec /bin/sleep 60\n")
	coder2 := writeSeat("coder-2", "#!/bin/sh\nexec /bin/sleep 60\n")
	passthrough := writeSeat("amq", "#!/bin/sh\nwhile [ \"$#\" -gt 1 ]; do shift; done\nexec \"$1\"\n")
	nonce := "019c5a10-75d8-7eef-8db7-5ee77f70e7a5"
	agents := make([]AgentPlan, 0, 4)
	for i, seat := range []struct{ handle, argv string }{{"collab-lead", lead}, {"collab-consultant", consultant}, {"collab-1", coder}, {"collab-2", coder2}} {
		agents = append(agents, AgentPlan{
			Handle: seat.handle, Argv: []string{seat.argv}, Cwd: project,
			AdapterMode: AdapterModeMint, ResumePolicy: ResumeFresh,
			LaunchNonce: nonce, ConversationID: fmt.Sprintf("019c5a10-75d8-7eef-8db7-5ee77f70e7a%d", i+6),
		})
	}
	created, err := backend.Create(CreateRequest{
		ProjectRoot: project, Session: "collab", Plan: Plan{Version: PlanVersion, Agents: agents},
		AMQPath: passthrough, Root: root,
		Placement: &Placement{Target: PlacementTargetSession, Layout: PlacementLayoutMain, Consultant: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	panes := map[string]string{}
	for _, resource := range created.Binding.Resources.Resources {
		if resource.Agent != "" {
			panes[resource.Agent] = strings.TrimPrefix(resource.OpaqueID, "tmux:v1:pane:")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	geometry := func(handle string) [3]int {
		t.Helper()
		out, err := backend.run(ctx, backend.args("display-message", "-p", "-t", panes[handle], "#{pane_left} #{pane_top} #{pane_width}")...)
		if err != nil {
			t.Fatal(err)
		}
		fields := strings.Fields(out)
		if len(fields) != 3 {
			t.Fatalf("pane geometry for %s = %q", handle, out)
		}
		var result [3]int
		for i := range result {
			result[i], err = strconv.Atoi(fields[i])
			if err != nil {
				t.Fatal(err)
			}
		}
		return result
	}
	leadBox, consultantBox, coderBox := geometry("collab-lead"), geometry("collab-consultant"), geometry("collab-1")
	coder2Box := geometry("collab-2")
	if consultantBox[0] <= leadBox[0] || consultantBox[1] != leadBox[1] || coderBox[1] <= leadBox[1] || coder2Box[1] != coderBox[1] {
		t.Fatalf("consultant is not beside lead above one coder row: lead=%v consultant=%v coders=%v,%v", leadBox, consultantBox, coderBox, coder2Box)
	}
	if widthDelta := coderBox[2] - coder2Box[2]; widthDelta < -2 || widthDelta > 2 {
		t.Fatalf("coder widths are not equal: %v and %v", coderBox, coder2Box)
	}
	if ratio := leadBox[2] * 100 / (leadBox[2] + consultantBox[2]); ratio < 65 || ratio > 75 {
		t.Fatalf("lead width ratio = %d%%, lead=%v consultant=%v", ratio, leadBox, consultantBox)
	}
	if _, err := backend.run(ctx, backend.args("send-keys", "-t", panes["collab-consultant"], "-l", "consultant-input")...); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.run(ctx, backend.args("send-keys", "-t", panes["collab-consultant"], "Enter")...); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		data, err := os.ReadFile(marker)
		if err == nil && strings.TrimSpace(string(data)) == "consultant-input" {
			break
		}
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("consultant pane did not receive typed input")
		}
		time.Sleep(25 * time.Millisecond)
	}
}
