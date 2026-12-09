package dispatch

import (
	"encoding/json"
	"fmt"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

// Beads runs in the current project. A missing card is ordinary in auto mode.
type Beads struct {
	Run      func([]string) ([]byte, error)
	Required bool
}

func (b Beads) Resolve(item string) (*Card, error) {
	if _, ok := board.Bead(item); !ok {
		if b.Required {
			return nil, fmt.Errorf("invalid bead id %q", item)
		}
		return nil, nil
	}
	raw, err := b.Run([]string{"bd", "--readonly", "--sandbox", "where", "--json"})
	if err != nil {
		var answer struct{ Error string }
		if !b.Required && json.Unmarshal(raw, &answer) == nil && answer.Error == "no_beads_directory" {
			return nil, nil
		}
		return nil, err
	}
	raw, err = b.Run([]string{"bd", "--readonly", "--sandbox", "list", "--all", "--id", item, "--limit", "0", "--json"})
	if err != nil {
		return nil, err
	}
	var rows []Card
	if err = json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	if rows == nil {
		return nil, fmt.Errorf("unreadable Beads list response")
	}
	if len(rows) == 0 && !b.Required {
		return nil, nil
	}
	if len(rows) != 1 || rows[0].ID != item || rows[0].Status == "" {
		return nil, fmt.Errorf("cannot resolve exact card %s", item)
	}
	return &rows[0], nil
}

func (b Beads) Assign(item, seat string) error {
	_, err := b.Run([]string{"bd", "update", item, "--assignee", seat, "--status", "in_progress"})
	return err
}

// Move transfers a card the authorized predecessor already holds. bd's
// holder guard requires --force; the caller compares the current holder
// while holding the item lock rather than using --if-assignee with --force.
func (b Beads) Move(item, _, seat string) error {
	_, err := b.Run([]string{"bd", "update", item, "--assignee", seat, "--status", "in_progress", "--force"})
	return err
}
func (b Beads) Close(item, reason string) error {
	_, err := b.Run([]string{"bd", "close", item, "--force", "--reason", reason})
	return err
}
