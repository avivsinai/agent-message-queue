package board

import (
	"bytes"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func nativePublicActionRoots(t *testing.T, value reflect.Value, roots map[string]bool) {
	t.Helper()
	if !value.IsValid() || !value.CanInterface() {
		return
	}
	if value.Type() == reflect.TypeOf(Action{}) {
		action := value.Interface().(Action)
		for i := 0; i+1 < len(action.Argv); i++ {
			if action.Argv[i] != "--root" {
				continue
			}
			if len(action.Argv) < 2 || action.Argv[0] != "amq" || action.Argv[1] != "thread" && action.Argv[1] != "reply" {
				t.Errorf("non-routing action exposes --root: %+v", action)
				continue
			}
			roots[action.Argv[i+1]] = true
		}
		return
	}
	switch value.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !value.IsNil() {
			nativePublicActionRoots(t, value.Elem(), roots)
		}
	case reflect.Struct:
		if value.Type() == reflect.TypeOf(time.Time{}) {
			return
		}
		for i := range value.NumField() {
			field := value.Type().Field(i)
			if field.PkgPath != "" || field.Tag.Get("json") == "-" {
				continue
			}
			nativePublicActionRoots(t, value.Field(i), roots)
		}
	case reflect.Slice, reflect.Array:
		for i := range value.Len() {
			nativePublicActionRoots(t, value.Index(i), roots)
		}
	case reflect.Map:
		iter := value.MapRange()
		for iter.Next() {
			nativePublicActionRoots(t, iter.Key(), roots)
			nativePublicActionRoots(t, iter.Value(), roots)
		}
	}
}

func maskNativeRootArguments(data []byte, roots map[string]bool) []byte {
	for root := range roots {
		for from := 0; from < len(data); {
			i := bytes.Index(data[from:], []byte(root))
			if i < 0 {
				break
			}
			i += from
			prefix := strings.TrimRight(string(data[:i]), " \t\r\n\",'")
			if !strings.HasSuffix(prefix, "--root") {
				from = i + len(root)
				continue
			}
			masked := make([]byte, 0, len(data))
			masked = append(masked, data[:i]...)
			masked = append(masked, "[queue-root]"...)
			masked = append(masked, data[i+len(root):]...)
			data = masked
			from = i + len("[queue-root]")
		}
	}
	return data
}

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
	if len(model.Orders) != 1 || model.Orders[0].Key != publicMessageKey(order.Key) {
		t.Fatalf("standing order did not use an opaque message key: %+v", model.Orders)
	}
	settlement := Settlement{RequestID: message.ID, Root: root}
	request := Request{Message: message, Settlement: &settlement}
	publicRequest := request
	publicMessageRequest(&publicRequest)
	if publicRequest.Settlement.Root != publicRootRef(root) || request.Settlement.Root != root {
		t.Fatal("settlement projection did not separate public and private roots")
	}
	if len(model.Catalogue) != 2 {
		t.Fatalf("native catalogue entries = %d, want two", len(model.Catalogue))
	}
	foundKey := false
	for _, entry := range model.Catalogue {
		if len(entry.Attachments) == 1 {
			foundKey = entry.Attachments[0] == publicMessageKey(message.Key)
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
	if public.Key != publicMessageKey(message.Key) || public.Namespace != "amq:"+publicRootRef(base) || public.Root != publicRootRef(root) {
		t.Fatal("public message identity did not use opaque roots")
	}
	for i, copy := range public.Copies {
		if copy.Root != publicRootRef(message.Copies[i].Root) {
			t.Fatal("a public message copy retained its raw queue root")
		}
	}
	readRoot := ""
	for _, action := range actions {
		if action.Label == "Read exact thread" {
			for i := 0; i+1 < len(action.Argv); i++ {
				if action.Argv[i] == "--root" {
					readRoot = action.Argv[i+1]
				}
			}
		}
		if action.Label == "Detach this evidence from this task" {
			joined := strings.Join(action.Argv, " ")
			if !strings.Contains(joined, publicMessageKey(message.Key)) || strings.Contains(joined, message.Key) {
				t.Fatal("detach action did not use the public message key")
			}
		}
	}
	// This is the one routing exception: amq thread --root must receive the
	// actual root to read this exact thread. The public message fields above
	// do not expose that path, and owner actions use the opaque key instead.
	if readRoot != root {
		t.Fatal("exact-thread CLI action lost its required real queue root")
	}

	allowedRoots := map[string]bool{}
	nativePublicActionRoots(t, reflect.ValueOf(model), allowedRoots)
	if !allowedRoots[root] {
		t.Fatal("privacy proof did not find the exact-thread root argument")
	}
	for name, render := range nativeFaceRenderers(model, snapshot) {
		data, err := render()
		if err != nil {
			t.Fatalf("render %s: %v", name, err)
		}
		data = maskNativeRootArguments(data, allowedRoots)
		if bytes.Contains(data, []byte(home)) || bytes.Contains(data, []byte(fixtureConfigHome)) {
			t.Errorf("%s published a config home outside exact-message routing", name)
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
	// These two real queue roots have the same 48-bit public reference.
	a, b := "/r/f5d14058f6f4", "/r/11cc4bdb721e"
	if publicRootRef(a) != publicRootRef(b) {
		t.Fatalf("fixture roots no longer collide: %s %s", publicRootRef(a), publicRootRef(b))
	}
	const id = "2026-12-10T00-00-00.000Z_pid1_cccccccc"
	messages := map[string]Message{
		a + "#" + id: {Key: a + "#" + id, ID: id},
		b + "#" + id: {Key: b + "#" + id, ID: id},
	}
	public := publicMessageKey(a + "#" + id)
	if raw, ok := resolvePublicMessageKey(messages, public); ok {
		t.Errorf("linear resolution picked %q for an ambiguous public key", raw)
	}
	s := Snapshot{Messages: messages, evidence: &messageSource{publicKeys: publicMessageKeyIndex(messages)}}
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
		public := publicMessageKey(raw)
		if got, ok := (Snapshot{Messages: distinct}).ResolvePublicMessageKey(public); !ok || got != raw {
			t.Errorf("same ID under two bases resolved %q to %q, %v", public, got, ok)
		}
	}
	if publicMessageKey("/r/base-a#"+id) == publicMessageKey("/r/base-b#"+id) {
		t.Fatal("the public key ignores its base namespace")
	}
}
