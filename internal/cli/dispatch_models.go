package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/dispatch"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func differentReviewModelRequired(root *fsq.DeliveryRoot) (bool, error) {
	raw, err := root.ReadRegularNoFollow("meta/config.json")
	if errors.Is(err, os.ErrNotExist) {
		return false, root.VerifyBase()
	}
	if err != nil {
		return false, err
	}
	config, err := format.ParseContextStrict(raw)
	if err != nil {
		return false, err
	}
	value, present := config["dispatch"]
	if !present {
		return false, nil
	}
	settings, ok := value.(map[string]any)
	if !ok {
		return false, errors.New("dispatch must be an object")
	}
	value, present = settings["require_different_review_model"]
	if !present {
		return false, nil
	}
	required, ok := value.(bool)
	if !ok {
		return false, errors.New("dispatch.require_different_review_model must be a boolean")
	}
	return required, nil
}

func loadDispatchReviewModels(root *fsq.DeliveryRoot) (*board.Snapshot, func(), error) {
	required, err := differentReviewModelRequired(root)
	if err != nil {
		return nil, func() {}, &dispatch.ModelRefusal{Reason: "review_model_policy_invalid", Detail: fmt.Sprintf("read base-root dispatch policy: %v", err)}
	}
	if !required {
		return nil, func() {}, nil
	}
	snapshot, release, err := readDispatchModelSnapshot(root)
	if err != nil {
		return nil, func() {}, &dispatch.ModelRefusal{Reason: "review_model_source_unavailable", Detail: err.Error()}
	}
	return &snapshot, release, nil
}

// readDispatchModelSnapshot keeps the evidence context alive until the caller
// finishes projecting or comparing the returned snapshot.
func readDispatchModelSnapshot(root *fsq.DeliveryRoot) (board.Snapshot, func(), error) {
	identity, err := fsq.StableTreeIdentityInfo(root.FileInfo())
	if err != nil {
		return board.Snapshot{}, func() {}, err
	}
	home, err := amqhome.Dir()
	if err != nil {
		return board.Snapshot{}, func() {}, err
	}
	host, err := readBoardHostID(filepath.Join(home, "board-host-id"))
	if err != nil {
		return board.Snapshot{}, func() {}, fmt.Errorf("board host: %w", err)
	}
	store, err := board.NewStore(root.Base(), identity, host)
	if err != nil {
		return board.Snapshot{}, func() {}, err
	}
	cfg, warnings := board.LoadConfig(filepath.Join(home, board.ConfigFile), "")
	if len(warnings) > 0 {
		return board.Snapshot{}, func() {}, fmt.Errorf("board config: %s", strings.Join(warnings, ", "))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	s, err := store.ReadView(ctx)
	if err != nil {
		cancel()
		return s, func() {}, fmt.Errorf("read board publication: %w; refresh the board and retry", err)
	}
	if err = board.CheckFreshnessAt(s, cfg.Board, time.Now(), store.Freshness()); err != nil {
		return s, cancel, err
	}
	if err = root.VerifyBase(); err != nil {
		return s, cancel, err
	}
	return s, cancel, nil
}
