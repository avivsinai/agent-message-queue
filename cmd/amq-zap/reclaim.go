package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"golang.org/x/term"
)

func zapRunReclaim(args []string) int {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		zapUsage()
		return exitcode.ExitUsage
	}
	env := args[0]
	if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
		fmt.Fprintln(os.Stderr, "reclaim needs two confirmations at a terminal")
		return exitcode.ExitActionRequired
	}
	evidence, err := zapslot.InspectReclaim(env)
	if err != nil {
		return rootError(err, false)
	}
	if evidence.Reclaimed {
		s, err := zapslot.Reclaim(env, evidence, "", time.Time{}, time.Time{})
		if err != nil {
			return rootError(err, false)
		}
		fmt.Printf("reclaimed: env %s incarnation %s; gate closed/recovery\n", s.Env, s.Incarnation)
		return 0
	}
	fmt.Printf("Last transaction: %s\nPeer host: %s\nLast locally held record: %s\n", evidence.Tx, evidence.Peer, evidence.LastRecordAt.UTC().Format(time.RFC3339Nano))
	fmt.Printf("Work done on %s after %s is lost.\n", evidence.Peer, evidence.LastRecordAt.UTC().Format(time.RFC3339Nano))
	_, err = reclaimConfirmation(env)
	if err != nil {
		return rootError(err, false)
	}
	first := time.Now().UTC()
	fmt.Printf("Stop every seat on %s and any copy that can restart them.\n", evidence.Peer)
	_, err = reclaimConfirmation("retired " + evidence.Peer)
	if err != nil {
		return rootError(err, false)
	}
	second := time.Now().UTC()
	incarnation, err := zapRandomID()
	if err != nil {
		return rootError(err, false)
	}
	s, err := zapslot.Reclaim(env, evidence, incarnation, first, second)
	if err != nil {
		return rootError(err, false)
	}
	fmt.Printf("reclaimed: env %s incarnation %s; gate closed/recovery\n", s.Env, s.Incarnation)
	return 0
}

func reclaimConfirmation(want string) (string, error) {
	fmt.Printf("Type %q to continue: ", want)
	reader := bufio.NewReader(os.Stdin)
	text, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	text = strings.TrimSuffix(strings.TrimSuffix(text, "\n"), "\r")
	if text != want {
		return "", fmt.Errorf("reclaim confirmation did not match; no state changed")
	}
	return text, nil
}
