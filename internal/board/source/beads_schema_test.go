package source_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/source"
)

// Regression: a shared database at schema v66 stopped every seat whose new
// bd expected v74. The floor must coordinate one migration, never send each
// seat to migrate its own clone.
func TestBeadsSchemaMismatchNamesSingleMigratorRunbook(t *testing.T) {
	result := source.Beads{}.Build(nil, errors.New("exit status 1: schema version mismatch: database is at v66, binary expects v74"), time.Now())
	if !result.ReadFailed {
		t.Fatalf("schema mismatch is not a read failure: %+v", result)
	}
	for _, want := range []string{"schema version mismatch", "v66", "v74", "one designated seat", "COOP.md#tracker-schema-upgrade"} {
		if !strings.Contains(result.Detail, want) {
			t.Errorf("detail %q does not contain %q", result.Detail, want)
		}
	}
}
