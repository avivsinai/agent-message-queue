package board

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublicMessageRootsStayOpaqueWithoutBreakingActions(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	snapshot := fixtureNativeSnapshot()
	addNativeTaskContainers(t, &snapshot)
	t.Setenv("HOME", home)
	base := filepath.Join(home, "queue")
	root := filepath.Join(base, "fixture-coop")
	snapshot.BaseRoot = base
	snapshot.Input.Results[0].Result.AMQ.BaseRoot = base
	snapshot.Input.Results[0].Result.AMQ.Sessions[0].Path = root

	message := snapshot.Messages["history-fixture"]
	delete(snapshot.Messages, "history-fixture")
	message.Namespace = base
	message.Root = root
	message.Key = base + "#" + message.ID
	message.Copies = []MessageCopy{{Root: root, Session: message.Session}, {Root: base}}
	snapshot.Messages[message.Key] = message
	order := message
	order.ID = "standing-order"
	order.Key = base + "#" + order.ID
	order.Kind = "decision"
	order.From = reservedHuman
	order.To = nil
	order.Thread = OrdersThread
	order.Labels = []string{StandingOrderLabel}
	snapshot.Messages[order.Key] = order
	task := snapshot.Tasks["task-00000000000000000000000000000001"]
	task.Attachments = []string{message.Key}
	snapshot.Tasks[task.ID] = task

	before, err := snapshotBytes(&snapshot)
	if err != nil {
		t.Fatal(err)
	}
	model := snapshot.Project(DefaultConfig(), snapshot.PublishedAt, "fixture")
	ask := requestMessage("private-ask", "todo", "work/private", "user", []string{"builder"}, "s1", snapshot.PublishedAt)
	ask.Namespace = base
	ask.Key = base + "#" + ask.ID
	checkModel := requestSnapshot(ask).ProjectCheck(DefaultConfig(), snapshot.PublishedAt, Freshness{})
	if len(checkModel.openWork) != 1 || checkModel.openWork[0].Key != ask.Key {
		t.Fatalf("ProjectCheck did not retain the exact private request key: %+v", checkModel.openWork)
	}
	if len(model.Orders) != 1 || model.Orders[0].Key != publicMessageKey(order.Key, testLabelKey) {
		t.Fatalf("standing order did not use an opaque message key: %+v", model.Orders)
	}
	settlement := Settlement{RequestID: message.ID, Root: root}
	request := Request{Message: message, Settlement: &settlement}
	publicRequest := request
	publicMessageRequest(&publicRequest, testLabelKey)
	if publicRequest.Settlement.Root != publicRootRef(root, testLabelKey) || request.Settlement.Root != root {
		t.Fatal("settlement projection did not separate public and private roots")
	}
	if len(model.Catalogue) != 2 {
		t.Fatalf("native catalogue entries = %d, want two", len(model.Catalogue))
	}
	foundKey := false
	for _, entry := range model.Catalogue {
		if len(entry.Attachments) == 1 {
			foundKey = entry.Attachments[0] == publicMessageKey(message.Key, testLabelKey)
		}
	}
	if !foundKey {
		t.Fatal("direct catalogue did not use the opaque message key")
	}

	var attachment *Attachment
	var actions []Action
	for _, column := range model.Columns {
		for i := range column.Cards {
			if len(column.Cards[i].Attachments) == 1 {
				attachment = &column.Cards[i].Attachments[0]
				actions = column.Cards[i].Actions
			}
		}
	}
	if attachment == nil {
		t.Fatal("native message attachment did not project")
	}
	public := attachment.Message
	if public.Key != publicMessageKey(message.Key, testLabelKey) || public.Namespace != "amq:"+publicRootRef(base, testLabelKey) || public.Root != publicRootRef(root, testLabelKey) {
		t.Fatal("public message identity did not use opaque roots")
	}
	for i, copy := range public.Copies {
		if copy.Root != publicRootRef(message.Copies[i].Root, testLabelKey) {
			t.Fatal("a public message copy retained its raw queue root")
		}
	}
	readCommand := ""
	for _, action := range actions {
		if action.Label == "Read exact thread" {
			readCommand = action.Command
		}
		if action.Label == "Detach this evidence from this task" {
			joined := strings.Join(action.Argv, " ")
			if !strings.Contains(joined, publicMessageKey(message.Key, testLabelKey)) || strings.Contains(joined, message.Key) {
				t.Fatal("detach action did not use the public message key")
			}
		}
	}
	// The printed command routes through its project session, never a raw root.
	if readCommand == "" || strings.Contains(readCommand, " --root ") || !strings.Contains(readCommand, "amq env") {
		t.Fatalf("exact-thread CLI action lost its project route: %s", readCommand)
	}

	for name, render := range nativeFaceRenderers(model, snapshot) {
		data, err := render()
		if err != nil {
			t.Fatalf("render %s: %v", name, err)
		}
		if bytes.Contains(data, []byte(" --root ")) || bytes.Contains(data, []byte("--root=")) {
			t.Errorf("%s published a raw --root argument", name)
		}
		if bytes.Contains(data, []byte(home)) || bytes.Contains(data, []byte(fixtureConfigHome)) {
			t.Errorf("%s published a config home", name)
		}
	}
	after, err := snapshotBytes(&snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("public projection modified the private snapshot")
	}
	if snapshot.Messages[message.Key].Root != root || snapshot.Tasks[task.ID].Attachments[0] != message.Key {
		t.Fatal("public projection modified private message joins")
	}
}

func TestPublicMessageKeyRefusesAmbiguousRoots(t *testing.T) {
	// A raw record and a saved public projection of that record collide.
	a := "/r/base-a"
	const id = "2026-12-10T00-00-00.000Z_pid1_cccccccc"
	public := publicMessageKey(a+"#"+id, testLabelKey)
	messages := map[string]Message{
		a + "#" + id: {Key: a + "#" + id, ID: id},
		public:       {Key: public, ID: id},
	}
	if raw, ok := resolvePublicMessageKey(messages, public, testLabelKey); ok {
		t.Errorf("linear resolution picked %q for an ambiguous public key", raw)
	}
	s := Snapshot{labelKey: testLabelKey, Messages: messages, evidence: &messageSource{publicKeys: publicMessageKeyIndex(messages, testLabelKey)}}
	if raw, ok := s.ResolvePublicMessageKey(public); ok {
		t.Errorf("indexed resolution picked %q for an ambiguous public key", raw)
	}
	if _, ok := s.MessageForPublicKey(public); ok {
		t.Error("MessageForPublicKey resolved an ambiguous key")
	}
	if raw, ok := s.ResolvePublicMessageKey(a + "#" + id); !ok || raw != a+"#"+id {
		t.Errorf("raw key did not resolve exactly: %q %v", raw, ok)
	}

	distinct := map[string]Message{
		"/r/base-a#" + id: {Key: "/r/base-a#" + id, ID: id},
		"/r/base-b#" + id: {Key: "/r/base-b#" + id, ID: id},
	}
	for raw := range distinct {
		public := publicMessageKey(raw, testLabelKey)
		if got, ok := (Snapshot{labelKey: testLabelKey, Messages: distinct}).ResolvePublicMessageKey(public); !ok || got != raw {
			t.Errorf("same ID under two bases resolved %q to %q, %v", public, got, ok)
		}
	}
	if publicMessageKey("/r/base-a#"+id, testLabelKey) == publicMessageKey("/r/base-b#"+id, testLabelKey) {
		t.Fatal("the public key ignores its base namespace")
	}
}
