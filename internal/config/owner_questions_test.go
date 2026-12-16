package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestOwnerQuestionGuidanceRequiredValues(t *testing.T) {
	for _, test := range []struct {
		name    string
		config  string
		want    bool
		wantErr bool
	}{
		{name: "missing is off", config: `{"owner_questions":{}}`},
		{name: "explicit false is off", config: `{"owner_questions":{"require_guidance":false}}`},
		{name: "explicit null is refused", config: `{"owner_questions":{"require_guidance":null}}`, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			base := t.TempDir()
			if err := os.Mkdir(filepath.Join(base, "meta"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(base, "meta", "config.json"), []byte(test.config), 0o600); err != nil {
				t.Fatal(err)
			}
			identity, err := fsq.SnapshotDeliveryRoot(base)
			if err != nil {
				t.Fatal(err)
			}
			root, err := fsq.OpenDeliveryRoot(base, identity)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			got, err := OwnerQuestionGuidanceRequired(root)
			if test.wantErr {
				if err == nil || !strings.Contains(err.Error(), "must be true or false") {
					t.Fatalf("error = %v, want boolean policy refusal", err)
				}
				return
			}
			if err != nil || got != test.want {
				t.Fatalf("required = %v, err = %v; want %v", got, err, test.want)
			}
		})
	}
}
