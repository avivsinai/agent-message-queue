package board

import (
	"bytes"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func nativePublicActionRoots(value reflect.Value, roots map[string]bool) {
	if !value.IsValid() || !value.CanInterface() {
		return
	}
	if value.Type() == reflect.TypeOf(Action{}) {
		action := value.Interface().(Action)
		if len(action.Argv) < 2 || action.Argv[0] != "amq" || action.Argv[1] != "thread" {
			return
		}
		for i := 0; i+1 < len(action.Argv); i++ {
			if action.Argv[i] == "--root" {
				roots[action.Argv[i+1]] = true
			}
		}
		return
	}
	switch value.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !value.IsNil() {
			nativePublicActionRoots(value.Elem(), roots)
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
			nativePublicActionRoots(value.Field(i), roots)
		}
	case reflect.Slice, reflect.Array:
		for i := range value.Len() {
			nativePublicActionRoots(value.Index(i), roots)
		}
	case reflect.Map:
		iter := value.MapRange()
		for iter.Next() {
			nativePublicActionRoots(iter.Key(), roots)
			nativePublicActionRoots(iter.Value(), roots)
		}
	}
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
	nativePublicActionRoots(reflect.ValueOf(model), allowedRoots)
	if !allowedRoots[root] {
		t.Fatal("privacy proof did not find the exact-thread root argument")
	}
	for name, render := range nativeFaceRenderers(model, snapshot) {
		data, err := render()
		if err != nil {
			t.Fatalf("render %s: %v", name, err)
		}
		for privateRoot := range allowedRoots {
			data = bytes.ReplaceAll(data, []byte(privateRoot), []byte("[queue-root]"))
		}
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
