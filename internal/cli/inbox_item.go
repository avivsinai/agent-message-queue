package cli

import "time"

type inboxItem struct {
	ID       string         `json:"id"`
	From     string         `json:"from"`
	To       []string       `json:"to"`
	Thread   string         `json:"thread"`
	Subject  string         `json:"subject"`
	Created  string         `json:"created"`
	Body     string         `json:"body,omitempty"`
	Notify   string         `json:"notify,omitempty"`
	Priority string         `json:"priority,omitempty"`
	Kind     string         `json:"kind,omitempty"`
	Labels   []string       `json:"labels,omitempty"`
	Context  map[string]any `json:"context,omitempty"`
	// ContextError records the first repeated context key the message's raw
	// frontmatter held, empty when none; additive JSON older readers ignore.
	ContextError  string            `json:"context_error,omitempty"`
	FromProject   string            `json:"from_project,omitempty"`
	ReplyProject  string            `json:"reply_project,omitempty"`
	MovedToCur    bool              `json:"moved_to_cur"`
	MovedToDLQ    bool              `json:"moved_to_dlq,omitempty"`
	ParseError    string            `json:"parse_error,omitempty"`
	ReplyBy       string            `json:"reply_by,omitempty"`
	NewsBy        string            `json:"news_by,omitempty"`
	Completion    *threadOpenRecipe `json:"completion,omitempty"`
	FailureReason string            `json:"-"`
	Refs          []string          `json:"-"`
	// Passive is !wakeEligible(header) for a valid header; a message whose
	// header does not parse or validate is never passive.
	Passive  bool      `json:"-"`
	Filename string    `json:"-"` // actual filename on disk
	SortKey  time.Time `json:"-"`
}

func (i inboxItem) GetCreated() string {
	return i.Created
}

func (i inboxItem) GetID() string {
	return i.ID
}

func (i inboxItem) GetRawTime() time.Time {
	return i.SortKey
}

type drainItem = inboxItem

type monitorItem = inboxItem
