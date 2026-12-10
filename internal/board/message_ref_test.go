package board

import (
	"strings"
	"testing"
)

func TestPublicMessageKeysHideRootsAndResolveExactly(t *testing.T) {
	first := requestMessage("shared", "todo", "work-one", "lead", []string{"worker"}, "one", requestNow)
	first.Copies = append(first.Copies, MessageCopy{Root: "/base/two", Session: "two", Agents: []string{"worker"}})
	second := requestMessage("other", "todo", "work-two", "lead", []string{"worker"}, "two", requestNow)
	state := requestSnapshot(first, second)
	model := publicPathModel(state.Project(DefaultConfig(), requestNow, "test"))
	if len(model.Requests.Recent) != 2 {
		t.Fatalf("recent requests = %d, want 2", len(model.Requests.Recent))
	}
	rawKeys := map[string]string{first.ID: first.Key, second.ID: second.Key}
	printedKeys := map[string]string{}
	for _, request := range model.Requests.Recent {
		message := request.Message
		raw := rawKeys[message.ID]
		if message.Key != publicMessageKey(raw) || !strings.HasSuffix(message.Key, "#"+message.ID) {
			t.Errorf("public message key = %q, want the shared opaque key for %q", message.Key, raw)
		}
		for field, value := range map[string]string{"key": message.Key, "root": message.Root, "namespace": message.Namespace} {
			if strings.Contains(value, "/base") {
				t.Errorf("public %s leaks its queue path: %q", field, value)
			}
		}
		for _, copy := range message.Copies {
			if strings.Contains(copy.Root, "/base") {
				t.Errorf("public copy root leaks its queue path: %q", copy.Root)
			}
		}
		resolved, ok := state.ResolvePublicMessageKey(message.Key)
		if !ok || resolved != raw {
			t.Errorf("public key resolved to %q, %v; want raw key %q", resolved, ok, raw)
		}
		hydrated := state.verifiedMessage(message.Key)
		if hydrated.Key != raw || hydrated.Root != state.Messages[raw].Root {
			t.Errorf("public key hydrated key %q root %q, want exact private evidence", hydrated.Key, hydrated.Root)
		}
		printedKeys[message.ID] = message.Key
	}
	for raw, message := range state.Messages {
		if message.Key != raw {
			t.Errorf("private message key changed to %q for raw key %q", message.Key, raw)
		}
	}
	printed := printedKeys["shared"]
	prefix := strings.TrimSuffix(printed, "shared")
	for _, ref := range []string{
		"container:000000000000#shared",
		prefix,
		prefix + "shar",
		printed + "-suffix",
	} {
		if resolved, ok := state.ResolvePublicMessageKey(ref); ok {
			t.Errorf("forged or partial ref %q resolved to %q", ref, resolved)
		}
	}
}
