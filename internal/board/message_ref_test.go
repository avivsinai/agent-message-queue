package board

import (
	"strings"
	"testing"
)

func TestPublicPathModelDoesNotMutateInput(t *testing.T) {
	const key = "/base#request"
	model := Model{
		Inbox: Inbox{
			Items:    []OwnerItem{{ID: key}},
			Answered: []AnsweredItem{{ID: key}},
			Decided:  []DecidedRecord{{ID: key}},
			Older:    &OlderObligations{Owner: []OwnerItem{{ID: key}}},
		},
		Decisions: DecisionView{Records: []DecisionRecord{{DecidedRecord: DecidedRecord{ID: key}}}},
		Asks:      []Ask{{Key: key}},
		Orders:    []StandingOrder{{Key: key}},
		Requests: RequestView{Recent: []Request{{
			Message:    Message{Key: key},
			ReplacedBy: &RequestRef{ID: key},
			Recipients: []RequestRecipient{{DirectReplies: []string{key}}},
		}}},
	}
	public := publicPathModel(withTestLabelKeyModel(model))
	if public.Inbox.Items[0].ID != publicMessageKey(key, testLabelKey) || public.Inbox.Older.Owner[0].ID != publicMessageKey(key, testLabelKey) || public.Requests.Recent[0].ReplacedBy.ID != publicMessageKey(key, testLabelKey) || public.Requests.Recent[0].Recipients[0].DirectReplies[0] != publicMessageKey(key, testLabelKey) {
		t.Fatalf("public projection did not redact references: %+v", public)
	}
	if model.Inbox.Items[0].ID != key || model.Inbox.Answered[0].ID != key || model.Inbox.Decided[0].ID != key || model.Inbox.Older.Owner[0].ID != key ||
		model.Decisions.Records[0].ID != key || model.Asks[0].Key != key || model.Orders[0].Key != key ||
		model.Requests.Recent[0].Message.Key != key || model.Requests.Recent[0].ReplacedBy.ID != key ||
		model.Requests.Recent[0].Recipients[0].DirectReplies[0] != key {
		t.Fatalf("public projection mutated its input: %+v", model)
	}
}

func TestPublicMessageKeysHideRootsAndResolveExactly(t *testing.T) {
	first := requestMessage("shared", "todo", "work-one", "lead", []string{"worker"}, "one", requestNow)
	first.Copies = append(first.Copies, MessageCopy{Root: "/base/two", Session: "two", Agents: []string{"worker"}})
	second := requestMessage("other", "todo", "work-two", "lead", []string{"worker"}, "two", requestNow)
	state := requestSnapshot(first, second)
	model := publicPathModel(withTestLabelKeyModel(state.Project(DefaultConfig(), requestNow, "test")))
	if len(model.Requests.Recent) != 2 {
		t.Fatalf("recent requests = %d, want 2", len(model.Requests.Recent))
	}
	rawKeys := map[string]string{first.ID: first.Key, second.ID: second.Key}
	printedKeys := map[string]string{}
	for _, request := range model.Requests.Recent {
		message := request.Message
		raw := rawKeys[message.ID]
		if message.Key != publicMessageKey(raw, testLabelKey) || !strings.HasSuffix(message.Key, "#"+message.ID) {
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
