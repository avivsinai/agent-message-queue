package board

import (
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Regression (t-leak-argv-root): public copy commands must resolve the owner's
// project without disclosing the authenticated queue's absolute path.
func TestPublicCopyCommandsOmitAbsoluteRoot(t *testing.T) {
	const root = "/private/authenticated/queue"
	question := QuestionPlan{Obligation: ObligationFacts{OpenerID: "ask", OwnerSession: "s1"}, Root: root}
	answer := question.copy("answer", "answer", "")
	if answer.ProjectHint() != projectFolderHint || strings.Contains(answer.Command, projectFolderHint) {
		t.Fatalf("project hint is not separate display text: %+v", answer)
	}

	messageAction, ok := MessageAgent(root, "", "worker")
	if !ok {
		t.Fatal("base message action was refused")
	}
	threadAction, ok := ShowThread(root+"/s1", "s1", "p2p/lead__user")
	if !ok {
		t.Fatal("thread action was refused")
	}
	sessionList, ok := SessionList(root, "s1")
	if !ok {
		t.Fatal("session-list action was refused")
	}
	exact := messageActions(Message{ID: "ask", Thread: "p2p/lead__user", Root: root})
	if len(exact) != 1 {
		t.Fatalf("exact-message actions = %+v", exact)
	}

	ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	ask.Root = root
	answered := requestMessage("answered", "answer", ask.Thread, reservedHuman, []string{"lead"}, "s1", requestNow, ask.ID)
	items := answeredItems(map[string]Message{ask.Key: ask, answered.Key: answered}, nil, requestNow)
	if len(items) != 1 || items[0].Read == nil {
		t.Fatalf("answered items = %+v", items)
	}

	for _, tc := range []struct {
		name    string
		argv    []string
		command string
	}{
		{name: "question answer", argv: answer.Argv, command: answer.Command},
		{name: "base message", argv: messageAction.Argv, command: messageAction.Command},
		{name: "show thread", argv: threadAction.Argv, command: threadAction.Command},
		{name: "model-change thread", command: ownerThreadCheck(root, "s1", "p2p/lead__user")},
		{name: "owner launch recovery", argv: sessionList.Argv, command: sessionList.Command},
		{name: "message action", argv: exact[0].Argv, command: exact[0].Command},
		{name: "answered question", argv: items[0].Read.Argv, command: items[0].Read.Command},
		{name: "model-error requests", command: modelErrorInspectCommand(Model{}, Station{Handle: "worker"}, []openWorkAsk{{root: root}})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertPublicCommand(t, tc.argv, tc.command, root)
		})
	}
}

func assertPublicCommand(t *testing.T, argv []string, command, root string) {
	t.Helper()
	if strings.Contains(command, root) || strings.Contains(command, "--root") {
		t.Fatalf("public command exposes a root: %q", command)
	}
	if !strings.HasPrefix(command, "(unset AM_ROOT AM_BASE_ROOT AM_SESSION AM_ROOT_ID AM_BASE_ROOT_ID AMQ_GLOBAL_ROOT; amq_context=") {
		t.Fatalf("public command does not establish its own route: %q", command)
	}
	if !strings.Contains(command, "$AM_BASE_ROOT_ID") || !strings.Contains(command, "run this from the project folder") {
		t.Fatalf("public command does not bind the project identity: %q", command)
	}
	if strings.Contains(command, "--ignore-session-pin") || strings.Contains(command, projectFolderHint) {
		t.Fatalf("public command mixes routing or display text into execution: %q", command)
	}
	for i, arg := range argv {
		if arg == "--root" || strings.Contains(arg, root) {
			t.Fatalf("public argv exposes a root at %d: %v", i, argv)
		}
	}
	if output, err := exec.Command("/bin/sh", "-n", "-c", command).CombinedOutput(); err != nil {
		t.Fatalf("root-free command does not parse: %v\n%s\n%s", err, output, command)
	}
}
