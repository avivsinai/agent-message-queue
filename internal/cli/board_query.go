package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
)

const (
	maxBoardQueryStdout = 8 << 20
	maxBoardQueryStderr = 64 << 10
	boardUpgradeHint    = "run `amq upgrade --all` or upgrade amq-board with your package manager"
)

type limitedBuffer struct {
	buf      bytes.Buffer
	limit    int
	overflow bool
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.buf.Len() < l.limit {
		keep := min(len(p), l.limit-l.buf.Len())
		_, _ = l.buf.Write(p[:keep])
		if keep < len(p) {
			l.overflow = true
		}
	} else if len(p) > 0 {
		l.overflow = true
	}
	return len(p), nil
}

func findBoardCompanion() (string, error) {
	name := "amq-board"
	if executable, err := os.Executable(); err == nil {
		if strings.EqualFold(filepath.Ext(executable), ".exe") {
			name += ".exe"
		}
		sibling := filepath.Join(filepath.Dir(executable), name)
		info, statErr := os.Stat(sibling)
		if statErr == nil && info.Mode().IsRegular() {
			return sibling, nil
		}
		if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
			return "", fmt.Errorf("inspect amq-board next to amq: %w", statErr)
		}
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return "", ActionRequiredError("amq-board is required to read board projections; %s", boardUpgradeHint)
	}
	return path, nil
}

func classifyBoardQueryError(subcommand string, timeout time.Duration, ctxErr, runErr error, stderr string) error {
	if ctxErr != nil {
		if errors.Is(ctxErr, context.DeadlineExceeded) {
			secs := int(timeout.Seconds())
			if secs < 1 {
				secs = 1
			}
			return fmt.Errorf("amq-board query %s did not finish within %ds", subcommand, secs)
		}
		return fmt.Errorf("amq-board query %s: %w", subcommand, ctxErr)
	}
	msg := sanitizeForTTY(strings.TrimSpace(stderr))
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) && exitErr.ExitCode() == ExitUsage {
		if msg != "" {
			return ActionRequiredError("installed amq-board does not support query %s (%s); %s", subcommand, msg, boardUpgradeHint)
		}
		return ActionRequiredError("installed amq-board does not support query %s; %s", subcommand, boardUpgradeHint)
	}
	if msg == "" {
		msg = sanitizeForTTY(runErr.Error())
	}
	return errors.New(msg)
}

func decodeBoardQueryJSON(subcommand string, raw []byte, overflow bool, out any, schema func() string) error {
	if overflow {
		return ActionRequiredError("amq-board query %s output exceeded %d bytes; %s", subcommand, maxBoardQueryStdout, boardUpgradeHint)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return ActionRequiredError("amq-board query %s returned unreadable output (%v); %s", subcommand, err, boardUpgradeHint)
	}
	if got := schema(); got != boardcontract.QuerySchemaV1 {
		return ActionRequiredError("amq-board query %s returned unsupported schema %q (want %q); %s", subcommand, got, boardcontract.QuerySchemaV1, boardUpgradeHint)
	}
	return nil
}

func runBoardCompanionJSON(timeout time.Duration, argv []string, stdin []byte, out any, schema func() string) error {
	bin, err := findBoardCompanion()
	if err != nil {
		return err
	}
	subcommand := ""
	if len(argv) >= 2 && argv[0] == "query" {
		subcommand = argv[1]
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, argv...)
	cmd.WaitDelay = time.Second
	stdout := &limitedBuffer{limit: maxBoardQueryStdout}
	stderr := &limitedBuffer{limit: maxBoardQueryStderr}
	if len(stdin) > 0 {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return classifyBoardQueryError(subcommand, timeout, ctx.Err(), err, stderr.buf.String())
	}
	return decodeBoardQueryJSON(subcommand, stdout.buf.Bytes(), stdout.overflow, out, schema)
}

func execQueryReviewModels(baseRoot, identity string, events []boardcontract.ReviewModelEvent) (boardcontract.ReviewModelsResponse, error) {
	payload, err := json.Marshal(events)
	if err != nil {
		return boardcontract.ReviewModelsResponse{}, err
	}
	var resp boardcontract.ReviewModelsResponse
	argv := boardcontract.ReviewModelsArgv(baseRoot, identity)
	if err := runBoardCompanionJSON(10*time.Second, argv, payload, &resp, func() string { return resp.Schema }); err != nil {
		return boardcontract.ReviewModelsResponse{}, err
	}
	return resp, nil
}

func execQueryReviewerCapacity(baseRoot, identity string) (boardcontract.ReviewerCapacityResponse, error) {
	var resp boardcontract.ReviewerCapacityResponse
	argv := boardcontract.ReviewerCapacityArgv(baseRoot, identity)
	if err := runBoardCompanionJSON(10*time.Second, argv, nil, &resp, func() string { return resp.Schema }); err != nil {
		return boardcontract.ReviewerCapacityResponse{}, err
	}
	return resp, nil
}

func execQueryStaleSettled(baseRoot, identity, me, session, callerRoot string, owedBy []string, dryRun bool) (boardcontract.StaleSettledResponse, error) {
	var resp boardcontract.StaleSettledResponse
	argv := boardcontract.StaleSettledArgv(baseRoot, identity, me, session, callerRoot, owedBy, dryRun)
	if err := runBoardCompanionJSON(boardQueryTimeout(dryRun), argv, nil, &resp, func() string { return resp.Schema }); err != nil {
		return boardcontract.StaleSettledResponse{}, err
	}
	return resp, nil
}

func boardQueryTimeout(dryRun bool) time.Duration {
	if dryRun {
		return 10 * time.Second
	}
	return 60 * time.Second
}
