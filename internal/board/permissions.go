package board

import (
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
)

// ToolPermissionAnswer is a verified owner decision. Pending questions have no
// answer and appear only in the Inbox.
type ToolPermissionAnswer string

const (
	ToolPermissionAll         ToolPermissionAnswer = "all"
	ToolPermissionRemembered  ToolPermissionAnswer = "remembered"
	ToolPermissionRuleWritten ToolPermissionAnswer = "rule"
	ToolPermissionBlocked     ToolPermissionAnswer = "blocked"
)

// PermissionQuestion is the learned-pattern detail on an Inbox Permission item.
type PermissionQuestion struct {
	Pattern string `json:"pattern"`
	Example string `json:"example"`
	Project string `json:"project"`
	Risk    string `json:"risk"`
	Rule    string `json:"rule,omitempty"`
}

// ToolPermission is one decided learned pattern in one board queue root.
type ToolPermission struct {
	ID       string               `json:"id"`
	Pattern  string               `json:"pattern"`
	Example  string               `json:"example"`
	Project  string               `json:"project"`
	Risk     string               `json:"risk"`
	Answer   ToolPermissionAnswer `json:"answer"`
	Source   string               `json:"source"`
	LastSeen time.Time            `json:"last_seen"`
	Forget   *Action              `json:"forget,omitempty"`
	// Root routes Forget to the exact record. It is never public model data.
	Root    string `json:"-"`
	Session string `json:"session,omitempty"`
}

// ToolPermissionError is a root-local read failure without a filesystem path.
type ToolPermissionError struct {
	Project string `json:"project"`
	Code    string `json:"code"`
}

// ToolPermissions contains decided learned records and their filter counts.
type ToolPermissions struct {
	Items  []ToolPermission             `json:"items"`
	Counts map[ToolPermissionAnswer]int `json:"counts"`
	Errors []ToolPermissionError        `json:"errors,omitempty"`
}

// Filter returns one answer view without changing the complete model.
func (s *ToolPermissions) Filter(answer ToolPermissionAnswer) []ToolPermission {
	if s == nil {
		return nil
	}
	out := make([]ToolPermission, 0, len(s.Items))
	for _, item := range s.Items {
		if answer == ToolPermissionAll || item.Answer == answer {
			out = append(out, item)
		}
	}
	return out
}

type toolPermissionRoot struct {
	path, label, session string
}

type pendingPermissionKey struct {
	root, question string
}

func toolPermissionRoots(m *Model) ([]toolPermissionRoot, error) {
	approvals, err := ToolApprovalQueueRoots(m)
	if err != nil {
		return nil, err
	}
	base := m.queueMembership.BaseRoot
	label := m.queueMembership.Project
	if label == "" {
		label = "Owner"
	}
	roots := []toolPermissionRoot{{path: base, label: label}}
	seen := map[string]bool{filepath.Clean(base): true}
	for i, approval := range approvals {
		session := m.queueMembership.Sessions[i]
		if seen[filepath.Clean(approval.Path)] {
			continue
		}
		seen[filepath.Clean(approval.Path)] = true
		roots = append(roots, toolPermissionRoot{path: approval.Path, label: session.Name, session: session.Name})
	}
	return roots, nil
}

func permissionPattern(event permlearn.Event) string {
	part := event.Part
	if part == "" {
		part = event.Tool
	}
	if event.Tool == "Bash" {
		return "Run " + part
	}
	return strings.TrimSpace(event.Tool + " " + part)
}

func permissionExample(event permlearn.Event) string {
	if event.Part != "" {
		return event.Part
	}
	return event.Tool
}

func permissionSource(sources []permlearn.Source) string {
	prompt := slices.Contains(sources, permlearn.SourcePrompt)
	denied := slices.Contains(sources, permlearn.SourceDenied)
	switch {
	case prompt && denied:
		return "both"
	case denied:
		return "denied"
	default:
		return "asked"
	}
}

func permissionQuestion(record permlearn.PatternState, label string) PermissionQuestion {
	question := PermissionQuestion{Pattern: permissionPattern(record.Event), Example: permissionExample(record.Event),
		Project: label, Risk: string(permlearn.Class(record.Event))}
	if record.Question != nil {
		question.Rule = record.Question.AutoAllowRule
	}
	return question
}

func projectToolPermission(root *fsq.DeliveryRoot, scope toolPermissionRoot, record permlearn.PatternState) (ToolPermission, bool) {
	if record.Decision == nil {
		return ToolPermission{}, false
	}
	decision := *record.Decision
	answer := ToolPermissionRemembered
	switch decision.Kind {
	case permlearn.KindBlock:
		answer = ToolPermissionBlocked
	case permlearn.KindWrite:
		if decision.Applied && !decision.AutoAllowForgotten {
			answer = ToolPermissionRuleWritten
		}
	}
	item := ToolPermission{ID: permlearn.SettingsRuleReference(root, record.Key), Pattern: permissionPattern(record.Event),
		Example: permissionExample(record.Event), Project: scope.label, Risk: string(permlearn.Class(record.Event)),
		Answer: answer, Source: permissionSource(record.Sources), LastSeen: record.LastSeen.UTC(),
		Root: scope.path, Session: scope.session}
	if answer == ToolPermissionRuleWritten {
		action := newProjectAction(scope.path, scope.session, reservedHuman, "Forget permission", "amq", "permissions", "forget", string(record.Key))
		action.Purpose = ActionOwnerMutation
		item.Forget = &action
	}
	return item, true
}

// AttachToolPermissions reads only roots already admitted by the board's AMQ
// membership. It never scans the machine or reads settings files.
func AttachToolPermissions(m *Model) {
	if m == nil || m.ToolPermissions != nil {
		return
	}
	set := &ToolPermissions{Items: []ToolPermission{}, Counts: map[ToolPermissionAnswer]int{
		ToolPermissionAll: 0, ToolPermissionRemembered: 0, ToolPermissionRuleWritten: 0, ToolPermissionBlocked: 0,
	}}
	m.ToolPermissions = set
	roots, err := toolPermissionRoots(m)
	if err != nil {
		set.Errors = append(set.Errors, ToolPermissionError{Code: "membership_unavailable"})
		return
	}
	pending := map[pendingPermissionKey]PermissionQuestion{}
	for _, scope := range roots {
		identity, err := fsq.SnapshotDeliveryRoot(scope.path)
		if err != nil {
			set.Errors = append(set.Errors, ToolPermissionError{Project: scope.label, Code: "read_failed"})
			continue
		}
		root, err := fsq.OpenDeliveryRoot(scope.path, identity)
		if err != nil {
			set.Errors = append(set.Errors, ToolPermissionError{Project: scope.label, Code: "read_failed"})
			continue
		}
		store := permlearn.StoreFromRoot(root)
		records, err := store.List()
		closeErr := store.Close()
		if err != nil || closeErr != nil {
			set.Errors = append(set.Errors, ToolPermissionError{Project: scope.label, Code: "read_failed"})
			continue
		}
		for _, record := range records {
			if record.Decision == nil && record.Question != nil && record.Status == permlearn.Pending &&
				record.SuppressUntil.IsZero() && !record.PhoneClosed && !record.ClosePending {
				pending[pendingPermissionKey{root: filepath.Clean(scope.path), question: record.Question.ID}] = permissionQuestion(record, scope.label)
				continue
			}
			item, ok := projectToolPermission(root, scope, record)
			if !ok {
				continue
			}
			set.Items = append(set.Items, item)
			set.Counts[ToolPermissionAll]++
			set.Counts[item.Answer]++
		}
	}
	slices.SortStableFunc(set.Items, func(a, b ToolPermission) int {
		if !a.LastSeen.Equal(b.LastSeen) {
			return b.LastSeen.Compare(a.LastSeen)
		}
		return strings.Compare(a.ID, b.ID)
	})
	for i := range m.Inbox.Items {
		item := &m.Inbox.Items[i]
		if item.Kind != "permission" {
			continue
		}
		question := item.ID[strings.LastIndex(item.ID, "#")+1:]
		if detail, ok := pending[pendingPermissionKey{root: filepath.Clean(item.permissionRoot), question: question}]; ok {
			copy := detail
			item.Permission = &copy
		}
	}
}
