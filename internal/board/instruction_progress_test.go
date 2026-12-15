package board

import (
	"strings"
	"testing"
	"time"
)

func TestInstructionProgressAssigneeOnly(t *testing.T) {
	now := time.Date(2026, time.January, 3, 12, 0, 0, 0, time.UTC)
	root := "/queue"
	msg := func(id, from string, to []string, kind, thread string, refs []string, at time.Time) Message {
		key := root + "#" + id
		return Message{Namespace: root, Root: root, Key: key, ID: id, Thread: thread, From: from, To: to, Kind: kind, Refs: refs,
			Created: at.Format(time.RFC3339Nano), Copies: []MessageCopy{{Root: root, Agents: append([]string{from}, to...)}}, Body: "x"}
	}
	messages := map[string]Message{}
	for _, m := range []Message{
		msg("todo-linked", "lead", []string{"coder"}, "todo", "p2p/coder__lead", []string{"order-linked"}, now.Add(-20*time.Hour)),
		msg("status-linked", "coder", []string{"lead"}, "status", "p2p/coder__lead", []string{"todo-linked"}, now.Add(-10*time.Hour)),
		msg("todo-other", "lead", []string{"coder", "lead2"}, "todo", "owner-instructions", []string{"order-other"}, now.Add(-20*time.Hour)),
		msg("status-other", "lead2", []string{"lead"}, "status", "owner-instructions", []string{"todo-other"}, now.Add(-10*time.Hour)),
		msg("todo-wrong-session", "lead", []string{"coder"}, "todo", "p2p/coder__lead", []string{"order-wrong-session"}, now.Add(-20*time.Hour)),
		msg("status-wrong-session", "coder", []string{"lead"}, "status", "p2p/coder__lead", []string{"todo-wrong-session"}, now.Add(-10*time.Hour)),
		msg("todo-sub-session", "lead", []string{"coder"}, "todo", "p2p/coder__lead", []string{"order-sub-session"}, now.Add(-20*time.Hour)),
		msg("status-sub-session", "coder", []string{"lead"}, "status", "p2p/coder__lead", []string{"todo-sub-session"}, now.Add(-10*time.Hour)),
	} {
		if strings.HasSuffix(m.ID, "wrong-session") {
			m.Namespace = "/queue-other"
			m.Root = "/queue-other"
			m.Key = "/queue-other#" + m.ID
		}
		if strings.HasSuffix(m.ID, "sub-session") {
			m.Root, m.Session = root+"/feat", "feat"
			m.Copies = []MessageCopy{{Root: root + "/feat", Session: "feat", Agents: m.Copies[0].Agents}}
		}
		messages[m.Key] = m
	}
	order := func(id string) OwnerInstruction {
		return OwnerInstruction{Root: root, ID: id, Type: "instruction", State: "open", Created: now.Add(-30 * time.Hour).Format(time.RFC3339),
			PromotionID: "promote-" + id, CurrentID: "promote-" + id, PromotedAt: now.Add(-30 * time.Hour).Format(time.RFC3339), Assignee: "coder", Words: id}
	}
	s := Snapshot{Generation: 1, PublishedAt: now, BaseRoot: root, Messages: messages, labelKey: testLabelKey,
		Input: Input{Dir: "/work", Results: []NamedResult{
			{Name: "amq", Result: Result{Status: StatusOK, AMQ: &AMQContext{Project: "proj"}, InstructionsRead: true,
				Instructions: []OwnerInstruction{order("order-linked"), order("order-other"), order("order-wrong-session"), order("order-sub-session")}}},
			{Name: "amq-history", Result: Result{Status: StatusOK}},
		}},
		Tasks: map[string]Task{}, Facts: map[string]AliasFact{}, Dismissed: map[string]bool{}, ActionCancelled: map[string]bool{}}
	models := map[string]Model{
		"Project":          s.Project(DefaultConfig(), now, "test"),
		"ProjectCheck":     s.ProjectCheck(DefaultConfig(), now, Freshness{}),
		"ProjectCheckWith": s.ProjectCheckWith(DefaultConfig(), now, Freshness{}, nil),
	}
	for name, m := range models {
		if len(m.Instructions) != 4 || m.Instructions[0].ProgressAt == "" || m.Instructions[1].ProgressAt != "" || !m.Instructions[1].Overdue ||
			m.Instructions[2].ProgressAt != "" || !m.Instructions[2].Overdue || m.Instructions[3].ProgressAt != "" || !m.Instructions[3].Overdue {
			t.Fatalf("%s instructions = %+v", name, m.Instructions)
		}
	}
}
