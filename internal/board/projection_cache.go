package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const storedProjectionSchema = "amq/board-projection/v1"

// storedProjection is the small, public serve view left by background sync.
// The publication remains authoritative; this copy only avoids a cold serve
// rebuilding the same model before its first page.
type storedProjection struct {
	Schema       string           `json:"schema"`
	BaseRootID   string           `json:"base_root_id"`
	ProjectID    string           `json:"project_id"`
	HostID       string           `json:"host_id"`
	Generation   uint64           `json:"generation"`
	Config       FileConfig       `json:"config"`
	TeamRoots    []TeamRepository `json:"team_roots"`
	DisplayTitle string           `json:"display_title"`
	DailyDigest  string           `json:"daily_digest"`
	RetroMail    bool             `json:"retro_mail"`
	Model        Model            `json:"model"`
}

// projectionConfig is the part of cfg that the projection depends on. Of the
// other computers it is the name: a command can hold a private value.
func projectionConfig(cfg FileConfig) FileConfig {
	hosts := cfg.Usage.Hosts
	cfg.Usage.Hosts, cfg.Usage.Warnings = nil, nil
	for _, host := range hosts {
		cfg.Usage.Hosts = append(cfg.Usage.Hosts, usage.Host{Name: host.Name})
	}
	cfg.RejectedKeys, cfg.Deprecations, cfg.ReadFailed = nil, nil, false
	cfg.Board.Open = OpenSettings{}
	return cfg
}

func (p storedProjection) fileConfig() FileConfig {
	cfg := p.Config
	cfg.Board.TeamRoots = p.TeamRoots
	cfg.Board.DisplayTitle = p.DisplayTitle
	cfg.Board.DailyDigest = p.DailyDigest
	cfg.Board.RetroMail = p.RetroMail
	return projectionConfig(cfg)
}

// WriteStoredProjection leaves the completed background projection for the
// next cold serve. Atomic replacement keeps the previous usable copy on error.
func (s Store) WriteStoredProjection(ctx context.Context, state Snapshot, model Model, cfg FileConfig) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if state.Generation == 0 || model.Generation != state.Generation {
		return errors.New("stored projection generation does not match its publication")
	}
	cfg = projectionConfig(cfg)
	record := storedProjection{
		Schema: storedProjectionSchema, BaseRootID: state.BaseRootID, ProjectID: state.ProjectID,
		HostID: state.HostID, Generation: state.Generation, Config: cfg,
		TeamRoots: cfg.Board.TeamRoots, DisplayTitle: cfg.Board.DisplayTitle,
		DailyDigest: cfg.Board.DailyDigest, RetroMail: cfg.Board.RetroMail, Model: model,
	}
	data, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode stored projection: %w", err)
	}
	if _, err := s.writeFile("projection.json", data, 0o600); err != nil {
		return fmt.Errorf("write stored projection: %w", err)
	}
	return nil
}

// ReadStoredProjection returns only a copy for this exact queue and effective
// configuration. Its age is display data, not a freshness or write authority.
func (s Store) ReadStoredProjection(ctx context.Context, cfg FileConfig) (Model, bool, error) {
	if err := ctx.Err(); err != nil {
		return Model{}, false, err
	}
	if err := s.safeDirectory(); err != nil {
		return Model{}, false, err
	}
	data, err := fsq.ReadRegularNoFollowBounded(filepath.Join(s.Dir, "projection.json"), 128<<20)
	if errors.Is(err, os.ErrNotExist) {
		return Model{}, false, nil
	}
	if err != nil {
		return Model{}, false, fmt.Errorf("read stored projection: %w", err)
	}
	var record storedProjection
	if err := json.Unmarshal(data, &record); err != nil {
		return Model{}, false, fmt.Errorf("decode stored projection: %w", err)
	}
	if record.Schema != storedProjectionSchema || record.BaseRootID != s.BaseRootID ||
		record.ProjectID != s.ProjectID || record.HostID != s.HostID ||
		record.Generation == 0 || record.Model.Generation != record.Generation ||
		!reflect.DeepEqual(record.fileConfig(), projectionConfig(cfg)) {
		return Model{}, false, nil
	}
	model := record.Model
	model.BaseRoot, model.baseRootInput, model.labelKey = s.BaseRoot, s.baseRootInput, s.labelKey
	model.Config = cfg.Board
	return model, true, nil
}
