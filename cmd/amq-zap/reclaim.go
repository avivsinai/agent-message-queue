package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"golang.org/x/term"
)

func zapRunRecovery(args []string) int {
	var in io.Reader
	if term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())) {
		in = os.Stdin
	}
	return runConfirmedRecovery(args, in, os.Stdout)
}

func runConfirmedRecovery(args []string, in io.Reader, out io.Writer) int {
	var root, env, newEnv string
	switch {
	case len(args) == 2 && args[0] == "reclaim":
		env = args[1]
	case len(args) == 4 && args[0] == "reclaim" && args[1] == "--root" && args[2] != "":
		root, env = args[2], args[3]
	case len(args) == 6 && args[0] == "fork" && args[1] == "--root" && args[2] != "" && args[4] == "--as" && amqhome.ValidateZapEnv(args[5]) == nil:
		root, env, newEnv = args[2], args[3], args[5]
	default:
		zapUsage()
		return exitcode.ExitUsage
	}
	if amqhome.ValidateZapEnv(env) != nil || env == newEnv || strings.HasPrefix(root, "-") {
		zapUsage()
		return exitcode.ExitUsage
	}
	if in == nil {
		return reportRootError(fmt.Errorf("%s requires an owner terminal", args[0]), exitcode.ExitActionRequired, false)
	}
	e, err := zapslot.InspectRecovery(root, env, newEnv)
	var pending *zaptx.PendingRecovery
	if errors.As(err, &pending) {
		cmd := fmt.Sprintf("amq-zap abort --root %s %s", forkRootArg(pending.Root, env), pending.Tx)

		return rootError(fmt.Errorf("TX_IN_FLIGHT: run %s. If the peer is unreachable, run %s --settle-local", cmd, cmd), false)

	}
	if err != nil {
		return rootError(err, false)
	}
	var candidate string
	var first, second time.Time
	if !e.Reclaimed {
		reader := bufio.NewReader(in)
		warning := fmt.Sprintf("Work done on %s after checkpoint %s at epoch %d is lost.", e.Peer, e.Tx, e.Epoch)
		if newEnv != "" {
			warning = fmt.Sprintf("Start %s from this checkpoint without later work. %s keeps ownership of %s.", newEnv, e.Peer, env)
		}
		if _, err := fmt.Fprintf(out, "Environment: %s\nLast transaction: %s\nPeer host: %s\nPeer slot: %s\nEpoch: %d\nLast locally held record: %s\n%s\n",
			env, e.Tx, e.Peer, e.Remote, e.Epoch, e.LastRecordAt.UTC().Format(time.RFC3339Nano), warning); err != nil {
			return rootError(err, false)
		}
		if _, err := readRecoveryConfirmation(reader, out, e.LossText()); err != nil {
			return rootError(err, false)
		}
		first = time.Now().UTC()
		if newEnv == "" {
			if _, err := fmt.Fprintf(out, "Stop every seat on %s and any copy that can restart them.\n", e.Peer); err != nil {
				return rootError(err, false)
			}
			if _, err := readRecoveryConfirmation(reader, out, e.RetirementText()); err != nil {
				_, _ = fmt.Fprintf(out, "\nTo leave the remote owner in place, run amq-zap fork --root %s %s --as NEWENV\n", forkRootArg(root, env), env)
				return rootError(err, false)
			}
			second = time.Now().UTC()
		}
		candidate, err = zapRandomID()
		if err != nil {
			return rootError(err, false)
		}
	}
	s, err := zapslot.RecoverOwnership(root, env, newEnv, e, candidate, first, second)
	if err != nil {
		return rootError(err, false)
	}
	if _, err := fmt.Fprintf(out, "Environment %s incarnation %s, gate closed/recovery\nRun amq-zap reconcile %s to inspect the checkpoint before archiving and discharging it.\n", s.Env, s.Incarnation, s.Env); err != nil {
		return rootError(err, false)
	}
	return 0
}

func forkRootArg(root, env string) string {
	if root == "" {
		slot, err := zapslot.Load(env)
		if err != nil {
			return "ROOT"
		}
		root = slot.Root
	}
	if strings.ContainsFunc(root, format.IsControl) {
		return "ROOT"
	}
	return hookfile.ShellQuote(root)
}

func reclaimConfirmation(want string) (string, error) {
	return readRecoveryConfirmation(bufio.NewReader(os.Stdin), os.Stdout, want)
}

func readRecoveryConfirmation(reader *bufio.Reader, out io.Writer, want string) (string, error) {
	if _, err := fmt.Fprintf(out, "Type %q to continue: ", want); err != nil {
		return "", err
	}
	text, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	text = strings.TrimSuffix(strings.TrimSuffix(text, "\n"), "\r")
	if text != want {
		return "", errors.New("confirmation did not match. No state changed")
	}
	return text, nil
}
