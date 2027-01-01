package plan

import (
	"fmt"
	"strings"
	"time"
)

// Word is the name of the stage for people.
func (s Stage) Word() string {
	switch s {
	case Building:
		return "build"
	case Merged:
		return "release"
	}
	return string(s)
}

// numberWords is the order and the wording of the numbers of a reason. The
// index stays in the data only: it has no meaning for a person.
var numberWords = []struct {
	name string
	text func(float64) string
}{
	{"waiting_hours", func(v float64) string { return "waits " + Span(v) }},
	{"opened_hours", func(v float64) string { return "opened " + Span(v) + " ago" }},
	{"oldest_hours", func(v float64) string { return "oldest waits " + Span(v) }},
	{"stage_hours", func(v float64) string { return "in this stage for " + Span(v) }},
	{"threshold_hours", func(v float64) string { return "check after " + Span(v) }},
	{"priority", count("priority %.0f")},
	{"remaining_hours", count("about %.1f h until users have it")},
	{"reviewer_rejection_rate", percent("this seat sends back %.0f %% of its reviews")},
	{"open_builds", count("open builds %.0f")},
	{"admission", count("limit %.0f")},
	{"window_left", percent("%.0f %% left")},
	{"use_per_task", percent("a task uses about %.0f %%")},
	{"active_tasks", count("tasks to pay for %.0f")},
	{"open_questions", count("questions open for the owner %.0f")},
	{"required_reviews", count("reviews needed %.0f")},
	{"authors", count("authors %.0f")},
	{"reviewers_before", count("possible reviewers %.0f")},
	{"reviewers_after", count("without this seat %.0f")},
}

func count(format string) func(float64) string {
	return func(v float64) string { return fmt.Sprintf(format, v) }
}

func percent(format string) func(float64) string {
	return func(v float64) string { return fmt.Sprintf(format, 100*v) }
}

// String is the reason for people, with its numbers. Every face prints it. A
// negative number is an unknown one and is not printed.
func (r Reason) String() string {
	var numbers []string
	for _, word := range numberWords {
		if v, ok := r.Numbers[word.name]; ok && v >= 0 {
			numbers = append(numbers, word.text(v))
		}
	}
	text := r.Text
	if len(numbers) > 0 {
		text += ": " + strings.Join(numbers, ", ")
	}
	if end, err := time.Parse(time.RFC3339, r.WaitFor); err == nil {
		return text + "; until " + end.Format("Mon 15:04 MST")
	}
	if r.WaitFor != "" {
		text += "; waits for " + r.WaitFor
	}
	return text
}

// Takers says how much work is ready and how many free workers can take it.
func (s StagePlan) Takers() string {
	if s.Stage == Building && (s.Blocked != 0 || s.Backlog != 0) {
		return fmt.Sprintf("%d ready, %d blocked, %d backlog; %s", s.Ready, s.Blocked, s.Backlog, takers(s.Available))
	}
	return takers(s.Available)
}

func takers(free int) string {
	if free == 1 {
		return "1 free worker can take one"
	}
	return fmt.Sprintf("%d free workers can take one", free)
}

// Span writes a number of hours as minutes, hours or days.
func Span(hours float64) string {
	switch {
	case hours < 1:
		return fmt.Sprintf("%.0f min", 60*max(0, hours))
	case hours < 48:
		return fmt.Sprintf("%.1f h", hours)
	}
	return fmt.Sprintf("%.0f days", hours/24)
}
