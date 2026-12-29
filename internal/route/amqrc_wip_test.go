package route

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

func TestDispatchWIPLimitParsingAndValidation(t *testing.T) {
	dir := t.TempDir()
	rcPath := filepath.Join(dir, ".amqrc")

	writeAndLoad := func(body string) AmqrcFile {
		t.Helper()
		if err := os.WriteFile(rcPath, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := (Walker{}).FindAmqrc(dir)
		if err != nil {
			t.Fatalf("FindAmqrc: %v", err)
		}
		return f
	}

	// Omitted wip_limit returns (0, 0, nil).
	f := writeAndLoad(`{"root":".agent-mail","dispatch":{"lead":"lead"}}`)
	perSeat, board, err := f.DispatchWIPLimit()
	if err != nil || perSeat != 0 || board != 0 {
		t.Fatalf("omitted wip_limit = (%d, %d, %v), want (0, 0, nil)", perSeat, board, err)
	}

	// Explicit positive limits parse cleanly.
	f = writeAndLoad(`{"root":".agent-mail","dispatch":{"lead":"lead","wip_limit":{"per_seat":2,"board":6}}}`)
	perSeat, board, err = f.DispatchWIPLimit()
	if err != nil || perSeat != 2 || board != 6 {
		t.Fatalf("positive wip_limit = (%d, %d, %v), want (2, 6, nil)", perSeat, board, err)
	}

	// Explicit zeros are valid and mean disabled.
	f = writeAndLoad(`{"root":".agent-mail","dispatch":{"wip_limit":{"per_seat":0,"board":0}}}`)
	perSeat, board, err = f.DispatchWIPLimit()
	if err != nil || perSeat != 0 || board != 0 {
		t.Fatalf("zero wip_limit = (%d, %d, %v), want (0, 0, nil)", perSeat, board, err)
	}

	// Negative values fail closed with ExitActionRequired.
	for _, body := range []string{
		`{"root":".agent-mail","dispatch":{"wip_limit":{"per_seat":-1,"board":4}}}`,
		`{"root":".agent-mail","dispatch":{"wip_limit":{"per_seat":2,"board":-2}}}`,
	} {
		f = writeAndLoad(body)
		_, _, err = f.DispatchWIPLimit()
		if exitcode.GetExitCode(err) != exitcode.ExitActionRequired || !strings.Contains(err.Error(), "dispatch.wip_limit") {
			t.Fatalf("negative %s: err = %v (exit %d), want ExitActionRequired", body, err, exitcode.GetExitCode(err))
		}
	}

	// Home-dir .amqrc ignores project-local dispatch WIP policy.
	home := t.TempDir()
	t.Setenv("HOME", home)
	homeRC := AmqrcFile{
		Dir:  home,
		Path: filepath.Join(home, ".amqrc"),
		Config: Amqrc{
			Dispatch: &struct {
				Lead     string `json:"lead"`
				WIPLimit *struct {
					PerSeat int `json:"per_seat,omitempty"`
					Board   int `json:"board,omitempty"`
				} `json:"wip_limit,omitempty"`
			}{
				WIPLimit: &struct {
					PerSeat int `json:"per_seat,omitempty"`
					Board   int `json:"board,omitempty"`
				}{PerSeat: 1, Board: 2},
			},
		},
	}
	perSeat, board, err = homeRC.DispatchWIPLimit()
	if err != nil || perSeat != 0 || board != 0 {
		t.Fatalf("home .amqrc wip_limit = (%d, %d, %v), want (0, 0, nil)", perSeat, board, err)
	}
}
