package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
)

// parseHandoffWaivers parses SEAT for base and session/NAME:SEAT for a child.
func parseHandoffWaivers(values []string) (map[zapstate.Handoff]bool, error) {
	result := make(map[zapstate.Handoff]bool, len(values))
	for _, value := range values {
		root, seat := "base", value
		if strings.HasPrefix(value, "session/") {
			var name string
			var ok bool
			name, seat, ok = strings.Cut(strings.TrimPrefix(value, "session/"), ":")
			if !ok || fsq.ValidateHandle(name) != nil {
				return nil, fmt.Errorf("invalid --no-handoff %q: use SEAT or session/NAME:SEAT", value)
			}
			root = "session/" + name
		}
		if fsq.ValidateHandle(seat) != nil || strings.Contains(seat, ":") {
			return nil, fmt.Errorf("invalid --no-handoff %q: use SEAT or session/NAME:SEAT", value)
		}
		key := zapstate.Handoff{Root: root, Seat: seat}
		if result[key] {
			return nil, fmt.Errorf("duplicate --no-handoff %q", value)
		}
		result[key] = true
	}
	return result, nil
}

// parseTransferArgs accepts the command's ENV before its flags.
func parseTransferArgs(command string, args []string) (string, string, map[zapstate.Handoff]bool, error) {
	if len(args) == 0 || fsq.ValidateHandle(args[0]) != nil {
		return "", "", nil, fmt.Errorf("expected %s ENV --to HOST", command)
	}
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	to := fs.String("to", "", "destination host (required)")
	var values zapListVar
	fs.Var(&values, "no-handoff", "waive a base SEAT or session/NAME:SEAT handoff (repeatable)")
	if err := fs.Parse(args[1:]); err != nil {
		return "", "", nil, err
	}
	if fs.NArg() != 0 || bridge.ValidateHost(*to) != nil {
		return "", "", nil, fmt.Errorf("expected %s ENV --to HOST", command)
	}
	waivers, err := parseHandoffWaivers(values)
	return args[0], *to, waivers, err
}
