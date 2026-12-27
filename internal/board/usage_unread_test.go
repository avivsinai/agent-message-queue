package board

import (
	"encoding/json"
	"strings"
	"testing"
)

// Seen in review: "fleet": null before the first usage read stops a script
// that loops over the rows.
func TestUnreadUsageHasAnEmptyFleetList(t *testing.T) {
	data, err := json.Marshal(publicUsageView(nil, UnreadUsage(false)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"fleet":[]`) {
		t.Fatalf("unread usage = %s, want an empty fleet list", data)
	}
}
