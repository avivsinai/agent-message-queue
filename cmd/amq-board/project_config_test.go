package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func TestLiveConfigFollowsProjectWIPLimit(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	project := t.TempDir()
	base := filepath.Join(project, ".agent-mail")
	if err := os.Mkdir(base, 0700); err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	live := &board.Live{
		Load: func() (board.FileConfig, []string) { return loadProjectConfig(project, base) },
		Now:  time.Now,
		Logf: func(format string, args ...any) { fmt.Fprintf(&log, format+"\n", args...) },
	}
	for _, step := range []struct {
		value string
		want  int
	}{{"2", 2}, {"3", 3}, {"0", 3}} {
		if err := os.WriteFile(filepath.Join(project, ".amqrc"), []byte(`{"root":".agent-mail","dispatch":{"wip_limit":`+step.value+`}}`), 0600); err != nil {
			t.Fatal(err)
		}
		if got := live.ReloadConfig().Board.WIPLimit; got != step.want {
			t.Fatalf("wip_limit %s: limit %d, want %d; log %s", step.value, got, step.want, &log)
		}
	}
	if !strings.Contains(log.String(), "edit refused") || !strings.Contains(log.String(), "dispatch.wip_limit") {
		t.Fatalf("the refused value was not logged: %s", &log)
	}
}
