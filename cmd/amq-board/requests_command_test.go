package main

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func TestSelectedCardAttachmentUsesPublicMessageKey(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	public := ""
	for _, item := range f.model.Inbox.Items {
		if strings.HasSuffix(item.ID, "#"+f.opener) {
			public = item.ID
		}
	}
	if public == "" || public == f.key {
		t.Fatalf("public opener key = %q, raw %q", public, f.key)
	}
	taskID := ""
	for _, entry := range f.model.Catalogue {
		if entry.Title == "A task" {
			taskID = entry.ID
		}
	}
	if taskID == "" {
		t.Fatal("fixture task is missing")
	}
	if _, err := f.store.Apply(t.Context(), board.OwnerAction{Kind: "attach", TaskID: taskID, MessageKey: public}); err != nil {
		t.Fatal(err)
	}
	state, err := f.store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	model := state.ProjectFresh(board.DefaultConfig(), time.Now(), "test", f.store.Freshness())
	for _, asJSON := range []bool{false, true} {
		var out bytes.Buffer
		if err := writeSelection(t.Context(), &out, state, model, "", taskID, asJSON); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), f.key) || !strings.Contains(out.String(), public) {
			t.Fatalf("selected card JSON=%v leaked or lost its attachment key: %s", asJSON, out.String())
		}
	}
}

func TestFullJSONWithEvidenceUsesPublicMessageKeys(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	state, err := f.store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	model := state.ProjectFresh(board.DefaultConfig(), time.Now(), "test", f.store.Freshness())
	if err := state.FillModel(t.Context(), &model, true); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	var document board.Model
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, requests := range [][]board.Request{document.Requests.Recent, document.Requests.Older, document.Requests.Undated} {
		for _, request := range requests {
			if request.Message.ID != f.opener {
				continue
			}
			found = true
			message := request.Message
			if message.Key != model.PublicMessageKey(f.key) || message.Key == f.key || message.Root == state.Messages[f.key].Root || message.Namespace == f.store.BaseRoot {
				t.Fatalf("full JSON leaked request identity: %+v", message)
			}
		}
	}
	if !found {
		t.Fatal("full JSON omitted the fixture request")
	}
}

// CI run 48974768887: parallel runner load delayed a completed command's pipe copy beyond exec.WaitDelay. Run this process-level command test outside the parallel set.
func TestRequestsPageExactThreadCommandExecutes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX shell")
	}
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	var page strings.Builder
	if err := board.WriteHTML(&page, f.model, "test"); err != nil {
		t.Fatal(err)
	}
	document := page.String()
	start := strings.Index(document, `id="inbox/between"`)
	end := strings.Index(document, `id="teams"`)
	if start < 0 || end < start {
		t.Fatal("Between agents panel is missing")
	}
	var commands []string
	for _, line := range strings.Split(document[start:end], "\n") {
		i := strings.Index(line, "amq thread --id ")
		if i < 0 {
			continue
		}
		tag := strings.LastIndex(line[:i], "<textarea")
		if tag < 0 {
			continue
		}
		start := strings.Index(line[tag:i], ">")
		if start < 0 {
			t.Fatal("unterminated command textarea")
		}
		start += tag + 1
		end := strings.Index(line[start:], "</textarea>")
		if end < 0 {
			t.Fatal("unterminated command textarea body")
		}
		commands = append(commands, html.UnescapeString(line[start:start+end]))
	}
	if len(commands) == 0 {
		t.Fatal("Requests page printed no exact-thread command")
	}
	tools := t.TempDir()
	if err := os.Symlink(amqTestExe, filepath.Join(tools, "amq")); err != nil {
		t.Fatal(err)
	}
	ownerRoot := filepath.Join(f.store.BaseRoot, "owner")
	for _, command := range commands {
		threadID, want, unwanted := "publish", "When?", "Ready?"
		if strings.Contains(command, "--id internal") {
			threadID, want, unwanted = "internal", "Ready?", "When?"
		}
		if strings.Contains(command, " --root ") || !strings.Contains(command, "amq env --session owner") || !strings.Contains(command, "amq thread --id "+threadID+" --include-body") {
			t.Fatalf("printed command lost its project session route: %s", command)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
		cmd.Dir = f.projectDir
		cmd.Env = []string{"HOME=" + f.home, "PATH=" + tools + ":/usr/bin:/bin", "AMQ_NO_UPDATE_CHECK=1", "AMQ_NO_SELF_UPGRADE=1", "AM_ROOT=" + ownerRoot, "AM_BASE_ROOT=" + f.store.BaseRoot, "AM_SESSION=owner", "AM_ROOT_ID=wrong", "AM_BASE_ROOT_ID=wrong"}
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("printed command failed: %v: %s\ncommand: %s", err, out, command)
		}
		if !bytes.Contains(out, []byte(want)) || bytes.Contains(out, []byte(unwanted)) {
			t.Fatalf("printed command selected the wrong thread: %s", out)
		}
	}
}
