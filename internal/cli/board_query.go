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
	maxBoardQueryStdout   = 8 << 20
	maxBoardQueryStderr   = 64 << 10
	boardQueryParentGrace = 2 * time.Second
	boardMissingHint      = "install it with amq (see INSTALL.md)"
	boardUpgradeHint      = "run `amq upgrade --all` or upgrade amq-board with your package manager"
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

func companionFileName(baseName, executable string) string {
	if strings.EqualFold(filepath.Ext(executable), ".exe") {
		return baseName + ".exe"
	}
	return baseName
}

// findCompanion resolves a companion binary next to the running amq executable
// (including its symlink target directory), then falls back to PATH.
func findCompanion(baseName string) (string, bool, error) {
	executable, _ := os.Executable()
	return findCompanionFrom(baseName, executable, exec.LookPath)
}

func findCompanionFrom(baseName, executable string, lookPath func(string) (string, error)) (string, bool, error) {
	if executable != "" {
		candidates := []string{executable}
		if resolved, err := filepath.EvalSymlinks(executable); err == nil && filepath.Dir(resolved) != filepath.Dir(executable) {
			candidates = append(candidates, resolved)
		}
		for _, exe := range candidates {
			name := companionFileName(baseName, exe)
			sibling := filepath.Join(filepath.Dir(exe), name)
			info, statErr := os.Stat(sibling)
			if statErr == nil && info.Mode().IsRegular() {
				return sibling, true, nil
			}
			if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
				return "", false, fmt.Errorf("inspect %s next to amq: %w", baseName, statErr)
			}
		}
	}
	if path, err := lookPath(baseName); err == nil {
		return path, true, nil
	}
	return "", false, nil
}

func findBoardCompanion() (string, error) {
	path, found, err := findCompanion("amq-board")
	if err != nil {
		return "", err
	}
	if !found {
		return "", ActionRequiredError("amq-board is required to read board projections; %s", boardMissingHint)
	}
	return path, nil
}

func isGoRuntimeCrash(stderr string) bool {
	return strings.Contains(stderr, "panic:") || strings.Contains(stderr, "fatal error:") || strings.Contains(stderr, "\ngoroutine ")
}

func classifyBoardQueryError(subcommand string, timeout time.Duration, ctxErr, runErr error, stderr string) error {
	if errors.Is(ctxErr, context.DeadlineExceeded) {
		return TimeoutError("amq-board query %s did not finish within %ds", subcommand, int(timeout.Seconds()))
	}
	var exitErr *exec.ExitError
	if !errors.As(runErr, &exitErr) {
		var pathErr *fs.PathError
		if errors.As(runErr, &pathErr) && pathErr.Err != nil {
			return ActionRequiredError("amq-board could not be started (%s); %s", sanitizeForTTY(pathErr.Err.Error()), boardUpgradeHint)
		}
		return ActionRequiredError("amq-board could not be started; %s", boardUpgradeHint)
	}
	if isGoRuntimeCrash(stderr) {
		return ActionRequiredError("amq-board query %s failed (%s); run it again, or %s", subcommand, sanitizeForTTY(runErr.Error()), boardUpgradeHint)
	}
	if exitErr.ExitCode() == ExitUsage {
		return ActionRequiredError("installed amq-board does not support query %s; %s", subcommand, boardUpgradeHint)
	}
	msg := sanitizeForTTY(strings.TrimSpace(stderr))
	if exitErr.ExitCode() == ExitTimeout {
		if msg == "" {
			return TimeoutError("amq-board query %s did not finish within %ds", subcommand, int(timeout.Seconds()))
		}
		return TimeoutError("%s", msg)
	}
	if msg == "" {
		return ActionRequiredError("amq-board query %s failed (%s); run it again, or %s", subcommand, sanitizeForTTY(runErr.Error()), boardUpgradeHint)
	}
	return errors.New(msg)
}

func decodeBoardQueryJSON(subcommand string, raw []byte, overflow bool, out any) error {
	if overflow {
		return ActionRequiredError("amq-board query %s output exceeded %d bytes; %s", subcommand, maxBoardQueryStdout, boardUpgradeHint)
	}
	var header struct {
		Schema string `json:"schema"`
	}
	if err := json.Unmarshal(raw, &header); err != nil {
		return ActionRequiredError("amq-board query %s returned unreadable output (%v); %s", subcommand, err, boardUpgradeHint)
	}
	if header.Schema != boardcontract.QuerySchemaV1 {
		return ActionRequiredError("amq-board query %s returned unsupported schema %q (want %q); %s", subcommand, header.Schema, boardcontract.QuerySchemaV1, boardUpgradeHint)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return ActionRequiredError("amq-board query %s returned unreadable output (%v); %s", subcommand, err, boardUpgradeHint)
	}
	return nil
}

func decodeStaleSettledJSON(raw []byte, overflow bool) (boardcontract.StaleSettledResponse, error) {
	var resp boardcontract.StaleSettledResponse
	if err := decodeBoardQueryJSON("stale-settled", raw, overflow, &resp); err != nil {
		return boardcontract.StaleSettledResponse{}, err
	}
	if resp.Candidates == nil {
		return boardcontract.StaleSettledResponse{}, ActionRequiredError("amq-board query stale-settled returned incomplete output (missing candidates); %s", boardUpgradeHint)
	}
	return resp, nil
}

func runBoardCompanionJSON(timeout time.Duration, argv []string, stdin []byte, decode func([]byte, bool) error) error {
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
	return decode(stdout.buf.Bytes(), stdout.overflow)
}

func execQueryCoordinator(baseRoot, identity string) (boardcontract.CoordinatorResponse, error) {
	var resp boardcontract.CoordinatorResponse
	argv := boardcontract.CoordinatorArgv(baseRoot, identity)
	if err := runBoardCompanionJSON(10*time.Second+boardQueryParentGrace, argv, nil, func(raw []byte, overflow bool) error {
		return decodeBoardQueryJSON("coordinator", raw, overflow, &resp)
	}); err != nil {
		return boardcontract.CoordinatorResponse{}, err
	}
	return resp, nil
}

func execQueryReviewModels(baseRoot, identity string, events []boardcontract.ReviewModelEvent) (boardcontract.ReviewModelsResponse, error) {
	payload, err := json.Marshal(events)
	if err != nil {
		return boardcontract.ReviewModelsResponse{}, err
	}
	var resp boardcontract.ReviewModelsResponse
	argv := boardcontract.ReviewModelsArgv(baseRoot, identity)
	if err := runBoardCompanionJSON(10*time.Second+boardQueryParentGrace, argv, payload, func(raw []byte, overflow bool) error {
		return decodeBoardQueryJSON("review-models", raw, overflow, &resp)
	}); err != nil {
		return boardcontract.ReviewModelsResponse{}, err
	}
	return resp, nil
}

func execQueryReviewerCapacity(baseRoot, identity string) (boardcontract.ReviewerCapacityResponse, error) {
	var resp boardcontract.ReviewerCapacityResponse
	argv := boardcontract.ReviewerCapacityArgv(baseRoot, identity)
	if err := runBoardCompanionJSON(10*time.Second+boardQueryParentGrace, argv, nil, func(raw []byte, overflow bool) error {
		return decodeBoardQueryJSON("reviewer-capacity", raw, overflow, &resp)
	}); err != nil {
		return boardcontract.ReviewerCapacityResponse{}, err
	}
	return resp, nil
}

func execQueryStaleSettled(baseRoot, identity, me, session, callerRoot string, owedBy []string, dryRun bool) (boardcontract.StaleSettledResponse, error) {
	var resp boardcontract.StaleSettledResponse
	argv := boardcontract.StaleSettledArgv(baseRoot, identity, me, session, callerRoot, owedBy, dryRun)
	if err := runBoardCompanionJSON(boardQueryTimeout(dryRun), argv, nil, func(raw []byte, overflow bool) error {
		var err error
		resp, err = decodeStaleSettledJSON(raw, overflow)
		return err
	}); err != nil {
		return boardcontract.StaleSettledResponse{}, err
	}
	return resp, nil
}

func boardQueryTimeout(dryRun bool) time.Duration {
	if dryRun {
		return 10*time.Second + boardQueryParentGrace
	}
	return 60*time.Second + boardQueryParentGrace
}
