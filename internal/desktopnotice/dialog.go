package desktopnotice

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Ask shows one modal question on macOS. The first button is the safe default.
// It returns the original button index only for an exact button-label match.
func Ask(ctx context.Context, title, body string, buttons []string, giveUpAfter time.Duration) (picked int, answered bool, err error) {
	return ask(ctx, title, body, buttons, giveUpAfter, runtime.GOOS, exec.CommandContext)
}

func ask(ctx context.Context, title, body string, buttons []string, giveUpAfter time.Duration, goos string, command func(context.Context, string, ...string) *exec.Cmd) (int, bool, error) {
	if goos != "darwin" {
		return 0, false, nil
	}
	if len(buttons) < 1 || len(buttons) > 3 {
		return 0, false, errors.New("a dialog needs between one and three buttons")
	}
	if giveUpAfter <= 0 {
		return 0, false, errors.New("a dialog needs a positive give-up time")
	}
	clean := make([]string, len(buttons))
	seen := make(map[string]bool, len(buttons))
	quoted := make([]string, len(buttons))
	for i, button := range buttons {
		clean[i] = text(button)
		if clean[i] == "" || seen[clean[i]] {
			return 0, false, errors.New("dialog buttons must be nonempty and distinct")
		}
		seen[clean[i]] = true
		quoted[i] = appleScriptString(button)
	}
	seconds := int64((giveUpAfter + time.Second - 1) / time.Second)
	script := "set dialogResult to display dialog " + appleScriptString(body) +
		" with title " + appleScriptString(title) +
		" buttons {" + strings.Join(quoted, ", ") + "}" +
		" default button " + appleScriptString(buttons[0]) +
		" giving up after " + strconv.FormatInt(seconds, 10) +
		"\nreturn button returned of dialogResult"
	ctx, cancel := context.WithTimeout(ctx, giveUpAfter+5*time.Second)
	defer cancel()
	out, err := command(ctx, "osascript", "-e", script).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && strings.Contains(string(exit.Stderr), "User canceled") {
			return 0, false, nil
		}
		if ctx.Err() != nil {
			return 0, false, fmt.Errorf("osascript did not finish: %w", ctx.Err())
		}
		return 0, false, fmt.Errorf("osascript: %w", err)
	}
	result := strings.TrimSpace(string(out))
	label, ok := strings.CutPrefix(result, "button returned:")
	if !ok {
		return 0, false, fmt.Errorf("osascript returned an invalid result %q", result)
	}
	label = strings.TrimSpace(label)
	if label == "" {
		return 0, false, nil
	}
	for i := range clean {
		if label == clean[i] {
			return i, true, nil
		}
	}
	return 0, false, fmt.Errorf("osascript returned an unknown button %q", label)
}
