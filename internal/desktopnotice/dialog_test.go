package desktopnotice

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestAskUsesSafeDefaultAndReturnsExactOption(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake shell script")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "argv")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >\"$FAKE_ARGV\"\nprintf '%s' \"$FAKE_RESULT\"\n"
	if err := os.WriteFile(filepath.Join(dir, "osascript"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	answer := `Keep " & (do shell script "false") & "`
	t.Setenv("FAKE_ARGV", log)
	t.Setenv("FAKE_RESULT", answer)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	picked, answered, err := ask(context.Background(), `Owner "question"`, "Keep the old route?", []string{"Open board", "Not yet", answer}, 10*time.Minute, "darwin", exec.CommandContext)
	if err != nil || !answered || picked != 2 {
		t.Fatalf("ask = picked %d, answered %v, err %v", picked, answered, err)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`default button 1`,
		`giving up after 600`,
		`with title "Owner \"question\""`,
		`buttons {"Open board", "Not yet", "Keep \" & (do shell script \"false\") & \""}`,
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("script does not contain %q: %s", want, data)
		}
	}
}

func TestAskClosedOrUnsupportedDoesNotAnswer(t *testing.T) {
	if picked, answered, err := ask(context.Background(), "", "", []string{"Open board"}, time.Minute, "linux", nil); picked != 0 || answered || err != nil {
		t.Fatalf("unsupported platform = %d, %v, %v", picked, answered, err)
	}
	if runtime.GOOS == "windows" {
		t.Skip("fake shell script")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "osascript"), []byte("#!/bin/sh\nprintf ''\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if picked, answered, err := ask(context.Background(), "", "", []string{"Open board"}, time.Minute, "darwin", exec.CommandContext); picked != 0 || answered || err != nil {
		t.Fatalf("closed dialog = %d, %v, %v", picked, answered, err)
	}
}
