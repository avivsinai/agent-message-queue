package launch

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
)

// rexSharesTab reports whether the layout lives in the tab of the pane that
// launched it, beside panes that AMQ does not own. The binding owns its panes
// there, never the tab.
func rexSharesTab(binding BindingRecord) bool {
	return binding.Backend == LauncherRex && binding.Placement.Effective.Target == PlacementTargetCurrentWindow
}

// layoutWindow returns the tab as the layout of binding sees it. A tab that
// the layout shares shows only the panes that binding names and those in also,
// and is absent when it holds none of them.
func (inv rexInventory) layoutWindow(id string, binding BindingRecord, also ...string) (rexListedWindow, bool) {
	window, ok := inv.window(id)
	if !ok || !rexSharesTab(binding) {
		return window, ok
	}
	owned, _ := rexBoundBlocks(binding)
	owned = append(owned, also...)
	keep := func(panes []string) []string {
		return slices.DeleteFunc(slices.Clone(panes), func(id string) bool { return !slices.Contains(owned, id) })
	}
	window.Blocks, window.Terminals = keep(window.Blocks), keep(window.Terminals)
	return window, len(window.Blocks) > 0
}

// rexWindow returns the tab as the seat operation sees it: with the panes of
// its baseline, and the replacement pane once its id is known. A candidate
// binding names no other pane, and a settlement has no candidate.
func (s *SeatOpIntent) rexWindow(inv rexInventory, id string) (rexListedWindow, bool) {
	if replacement, ok := parseRexBlockResource(s.NewResource); ok {
		return inv.layoutWindow(id, s.Baseline, replacement)
	}
	return inv.layoutWindow(id, s.Baseline)
}

// rexTabNeighbors lists the panes beside the layout in a tab that it shares.
func rexTabNeighbors(inv rexInventory, id string, binding BindingRecord) []string {
	if !rexSharesTab(binding) {
		return nil
	}
	window, _ := inv.window(id)
	owned, _ := rexBoundBlocks(binding)
	return slices.DeleteFunc(slices.Clone(window.Blocks), func(id string) bool { return slices.Contains(owned, id) })
}

// rexReplaceHadNoEffect reports whether an interrupted replace left the tab as
// it was. The replace never reuses the old pane, so after it was dispatched
// only the exact baseline proves that, and in a shared tab only when every
// neighbor was there before: another pane may be the one whose id was lost.
func (s *SeatOpIntent) rexReplaceHadNoEffect(inv rexInventory, id string, bound, siblings []string, old string) bool {
	window, ok := s.rexWindow(inv, id)
	if !ok {
		return false
	}
	if window.holdsExactly(bound) {
		return !s.Dispatched || !slices.ContainsFunc(rexTabNeighbors(inv, id, s.Baseline), func(pane string) bool {
			return !slices.Contains(s.TabNeighbors, pane)
		})
	}
	return !s.Dispatched && len(siblings) > 0 && window.holdsExactly(siblings) && inv.live([]string{old}) == 0
}

// rebindCloseLauncherRefusal refuses a current_window rebind whose target is
// one of the panes the close owns. The create must never resolve a launcher
// after that pane has gone. When the target launcher is not a Rex pane, the
// inherited REX_BLOCK identifies an enclosing Rex pane or proves none exists.
func rebindCloseLauncherRefusal(placement Placement, binding BindingRecord) error {
	if placement.Target != PlacementTargetCurrentWindow || placement.LauncherPane == "" || binding.Backend != LauncherRex {
		return nil
	}
	owned, err := rexBoundBlocks(binding)
	if err != nil {
		return err
	}
	launcher := placement.LauncherPane
	if _, err := parseRexID(launcher, "block"); err != nil {
		launcher = strings.TrimSpace(os.Getenv("REX_BLOCK"))
	}
	launcher, err = parseRexID(launcher, "block")
	if err != nil {
		return err
	}
	if !slices.Contains(owned, launcher) {
		if launcher != placement.LauncherPane && os.Getenv("REX_BLOCK") == "" {
			return errors.New("the launcher cannot prove it is outside the layout that --rebind closes; run the rebind from a pane outside that layout")
		}
		return nil
	}
	return errors.New("the launcher pane belongs to the layout that --rebind closes; launch again from a pane outside the team")
}

// launcherPane names the Rex pane in which this process runs.
func (b *RexBackend) launcherPane() (string, error) {
	ctx, cancel := b.commandCallContext()
	defer cancel()
	p, err := b.probe(ctx)
	if err != nil {
		return "", err
	}
	if p.BlockID == nil {
		return "", errors.New("REX_BLOCK names no pane on this Rex server; run amq launch inside the Rex pane to open the team beside")
	}
	return "block:" + *p.BlockID, nil
}

// createBesideLauncher opens the whole layout beside the launcher pane with
// one atomic session.new_split call, so it never opens a part of it. Every
// pane, the launcher's included, gets an equal share, and the focus stays.
func (b *RexBackend) createBesideLauncher(req CreateRequest, p rexProbe, before rexInventory, detect DetectResult, preview PlacementPreview, layout rexLayoutNode) (CreateResult, error) {
	refuse := func(err error) (CreateResult, error) {
		return CreateResult{}, &DefinitePreCreateError{Err: err}
	}
	launcher, err := parseRexID(preview.Effective.LauncherPane, "block")
	if err != nil {
		return refuse(err)
	}
	at := slices.IndexFunc(before.Windows, func(window rexListedWindow) bool { return slices.Contains(window.Blocks, launcher) })
	if at < 0 {
		return refuse(fmt.Errorf("launcher pane block:%s is in no rex tab", launcher))
	}
	window := before.Windows[at]
	if launchedWindowName(window.Label) {
		return refuse(fmt.Errorf("launcher pane block:%s is in rex tab %q, which belongs to a managed layout", launcher, window.Label))
	}
	direction := "horizontal"
	if preview.Effective.Layout == PlacementLayoutRows {
		direction = "vertical"
	}
	ctx, cancel := b.createCallContext()
	defer cancel()
	instance, raw, err := b.guarded(ctx, p.InstanceID, window.Session, "session.new_split", map[string]any{
		"session_id": "session:" + window.Session, "anchor_id": "block:" + launcher, "direction": direction,
		"side": "after", "ratio": 1 / float64(len(req.Plan.Agents)+1), "focus": false, "layout": layout})
	if err != nil {
		var refused *rexRefusedError
		var scriptErr *rexScriptError
		// A split whose anchor does not exist opens nothing.
		if errors.As(err, &refused) || (errors.As(err, &scriptErr) && scriptErr.beforeMethod()) || rexPaneMissing(err) {
			return refuse(err)
		}
		return CreateResult{}, fmt.Errorf("split rex pane %s: %w (panes may exist; journal recovery must classify them)", launcher, err)
	}
	panes, err := parseRexSplitPanes(raw)
	if err != nil {
		return CreateResult{}, fmt.Errorf("split rex pane %s: %w (panes may exist; journal recovery must classify them)", launcher, err)
	}
	if len(panes) != len(req.Plan.Agents) {
		return CreateResult{}, fmt.Errorf("rex split returned panes %v for %d agents; journal recovery must classify them", panes, len(req.Plan.Agents))
	}
	if slices.Contains(panes, launcher) {
		return CreateResult{}, fmt.Errorf("rex split returned its launcher pane block:%s as a new pane; journal recovery must classify it", launcher)
	}
	return b.bindCreated(req, before, detect, preview, instance, window.ID, panes)
}

func parseRexSplitPanes(raw json.RawMessage) ([]string, error) {
	var split struct {
		BlockIDs rexList[string] `json:"block_ids"`
	}
	if err := json.Unmarshal(raw, &split); err != nil {
		return nil, fmt.Errorf("parse rex session.new_split: %w", err)
	}
	panes := make([]string, 0, len(split.BlockIDs))
	for _, id := range split.BlockIDs {
		pane, err := parseRexID(id, "block")
		if err != nil {
			return nil, err
		}
		panes = append(panes, pane)
	}
	return panes, nil
}
