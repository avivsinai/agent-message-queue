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

type boardQueryOps struct {
	reviewModels     func(ctx context.Context, baseRoot string, events []boardcontract.ReviewModelEvent) (boardcontract.ReviewModelsResponse, error)
	reviewerCapacity func(ctx context.Context, baseRoot string) (boardcontract.ReviewerCapacityResponse, error)
	staleSettled     func(ctx context.Context, baseRoot, me, session, callerRoot string, owedBy []string, dryRun bool) (boardcontract.StaleSettledResponse, error)
}

var boardQueries = boardQueryOps{
	reviewModels:     execQueryReviewModels,
	reviewerCapacity: execQueryReviewerCapacity,
	staleSettled:     execQueryStaleSettled,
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
		return "", ActionRequiredError("amq-board is required to read board projections; install amq-board next to amq or on PATH")
	}
	return path, nil
}

func runBoardCompanionJSON(ctx context.Context, args []string, stdin []byte, out any) error {
	bin, err := findBoardCompanion()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, bin, append([]string{"query"}, args...)...)
	var stdout, stderr bytes.Buffer
	if len(stdin) > 0 {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return errors.New(msg)
	}
	if err := json.Unmarshal(stdout.Bytes(), out); err != nil {
		return fmt.Errorf("decode amq-board query output: %w", err)
	}
	return nil
}

func execQueryReviewModels(ctx context.Context, baseRoot string, events []boardcontract.ReviewModelEvent) (boardcontract.ReviewModelsResponse, error) {
	payload, err := json.Marshal(events)
	if err != nil {
		return boardcontract.ReviewModelsResponse{}, err
	}
	var resp boardcontract.ReviewModelsResponse
	if err := runBoardCompanionJSON(ctx, []string{"review-models", "--root", baseRoot}, payload, &resp); err != nil {
		return boardcontract.ReviewModelsResponse{}, err
	}
	return resp, nil
}

func execQueryReviewerCapacity(ctx context.Context, baseRoot string) (boardcontract.ReviewerCapacityResponse, error) {
	var resp boardcontract.ReviewerCapacityResponse
	if err := runBoardCompanionJSON(ctx, []string{"reviewer-capacity", "--root", baseRoot}, nil, &resp); err != nil {
		return boardcontract.ReviewerCapacityResponse{}, err
	}
	return resp, nil
}

func execQueryStaleSettled(ctx context.Context, baseRoot, me, session, callerRoot string, owedBy []string, dryRun bool) (boardcontract.StaleSettledResponse, error) {
	args := []string{"stale-settled", "--root", baseRoot, "--me", me, "--session", session, "--target-root", callerRoot}
	if dryRun {
		args = append(args, "--dry-run")
	}
	for _, h := range owedBy {
		args = append(args, "--owed-by", h)
	}
	var resp boardcontract.StaleSettledResponse
	if err := runBoardCompanionJSON(ctx, args, nil, &resp); err != nil {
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
