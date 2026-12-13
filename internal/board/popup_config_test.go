package board

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPopupConfigIsOptInValidatedAndUserOwned(t *testing.T) {
	if got := DefaultConfig().Notifications.Popup; got != "" {
		t.Fatalf("default popup = %q, want off", got)
	}
	for _, tc := range []struct {
		name, body, want string
		project, warned  bool
	}{
		{name: "blocking", body: `{"notifications":{"popup":"blocking"}}`, want: NotificationPopupBlocking},
		{name: "explicit off", body: `{"notifications":{"popup":"off"}}`, want: "off"},
		{name: "invalid", body: `{"notifications":{"popup":"all"}}`, warned: true},
		{name: "project cannot enable", body: `{"notifications":{"popup":"blocking"}}`, project: true, warned: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "board.json")
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			var cfg FileConfig
			var warnings []string
			if tc.project {
				cfg, warnings = LoadConfig("", path)
			} else {
				cfg, warnings = LoadConfig(path, "")
			}
			if cfg.Board.Notifications.Popup != tc.want || (len(warnings) != 0) != tc.warned {
				t.Fatalf("popup = %q, warnings = %v; want %q, warned %v", cfg.Board.Notifications.Popup, warnings, tc.want, tc.warned)
			}
		})
	}
}
