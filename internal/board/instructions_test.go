package board

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestOwnerInstructionViewShowsLifecycleAndExactWords(t *testing.T) {
	now := time.Date(2026, time.January, 3, 12, 0, 0, 0, time.UTC)
	m := Build(Input{Now: now, Config: DefaultConfig(), Results: []NamedResult{{Name: "amq", Result: Result{
		Status: StatusOK,
		Instructions: []OwnerInstruction{
			{ID: "open-1", Type: "instruction", State: "open", Created: now.Add(-25 * time.Hour).Format(time.RFC3339), Assignee: "worker-a", Words: "Review the release evidence."},
			{ID: "done-1", Type: "decision", State: "done", Created: now.Add(-time.Hour).Format(time.RFC3339), Assignee: "worker-b", Words: "Use the safe option.", Reason: "Evidence is attached."},
		},
	}}}})
	if len(m.Instructions) != 2 || !m.Instructions[0].Overdue || m.Instructions[1].Overdue {
		t.Fatalf("built instructions = %#v", m.Instructions)
	}
	var view *ViewSpec
	for i := range boardViews {
		if boardViews[i].ID == "instructions" {
			view = &boardViews[i]
			break
		}
	}
	if view == nil {
		t.Fatal("owner instructions view is not registered")
	}
	fields, err := json.Marshal(view.fields(m))
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	view.text(&text, m)
	page := buildPage(m, "")
	var html strings.Builder
	if err := writePage(&html, m, page, viewRegistry{*view}, pageTemplate()); err != nil {
		t.Fatal(err)
	}
	for name, output := range map[string]string{"json": string(fields), "text": text.String(), "html": html.String()} {
		for _, want := range []string{"Review the release evidence.", "Use the safe option.", "open", "done"} {
			if !strings.Contains(output, want) {
				t.Errorf("%s does not contain %q", name, want)
			}
		}
	}
	if !strings.Contains(text.String(), "overdue") || !strings.Contains(html.String(), "Overdue") {
		t.Fatal("overdue is not shown in text and HTML")
	}
	if !strings.Contains(html.String(), "Evidence is attached.") {
		t.Fatal("resolution reason is not shown in HTML")
	}
}

func TestCheckFlagsOnlyOpenOwnerInstructionsOverdue(t *testing.T) {
	now := time.Date(2026, time.January, 3, 12, 0, 0, 0, time.UTC)
	m := Model{Generation: 1, PublishedAt: now, GeneratedAt: now, Instructions: []OwnerInstruction{
		{ID: "open-old", State: "open", Created: now.Add(-24 * time.Hour).Format(time.RFC3339), Assignee: "worker-a", Words: "Review the release evidence."},
		{ID: "open-new", State: "open", Created: now.Add(-24*time.Hour + time.Second).Format(time.RFC3339)},
		{ID: "done-old", State: "done", Created: now.Add(-72 * time.Hour).Format(time.RFC3339)},
		{ID: "conflicted-old", State: "open", ErrorCode: "conflict", Created: now.Add(-72 * time.Hour).Format(time.RFC3339)},
		{ID: "bad-time", State: "open", Created: "not-a-time"},
	}}
	problems, err := Check(m, DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	var overdue []Problem
	for _, problem := range problems {
		if problem.Kind == ProblemInstructionOverdue {
			overdue = append(overdue, problem)
		}
	}
	if len(overdue) != 1 {
		t.Fatalf("overdue problems = %#v", overdue)
	}
	problem := overdue[0]
	if problem.Request != "open-old" || problem.Handle != "worker-a" || !strings.Contains(problem.Text, "Review the release evidence.") {
		t.Fatalf("problem = %#v", problem)
	}
}
