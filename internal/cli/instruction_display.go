package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

type instructionDisplay struct {
	index    displayid.Index
	rootKey  string
	basePath string
	err      error
}

func loadInstructionDisplay(rootPath string, common *commonFlags) instructionDisplay {
	basePath := baseRootOf(rootPath)
	expectedBaseID := ""
	if !common.rootExplicit() && strings.TrimSpace(os.Getenv(envBaseRoot)) != "" {
		identity := launch.IdentityFromEnv(os.Environ())
		if filepath.IsAbs(identity.BaseRoot) && sameBaseTree(rootPath, identity.BaseRoot) {
			basePath = identity.BaseRoot
			expectedBaseID = identity.BaseRootID
		}
	}
	rootKey := "base"
	if !sameTreeIdentity(rootPath, basePath) {
		rootKey = "session/" + filepath.Base(rootPath)
	}
	base, err := openConfigAuthority(basePath, expectedBaseID)
	if err != nil {
		return instructionDisplay{rootKey: rootKey, basePath: basePath, err: err}
	}
	defer func() { _ = base.Close() }()
	index, err := displayid.Load(base)
	return instructionDisplay{index: index, rootKey: rootKey, basePath: basePath, err: err}
}

func displayKind(recordType string) displayid.Kind {
	if recordType == instruction.TypeStandingOrder {
		return displayid.KindStandingOrder
	}
	return displayid.KindOwnerRecord
}

func (d instructionDisplay) apply(record *instruction.Record) {
	if d.err != nil {
		record.DisplayStatus = "unavailable"
		record.DisplayReason = displayid.ErrorReason(d.err)
		if record.DisplayReason == "" {
			record.DisplayReason = "unreadable"
		}
		return
	}
	alias, found, err := d.index.Lookup(displayKind(record.Type), displayid.Target{Root: d.rootKey, ID: record.MessageID})
	if err != nil {
		record.DisplayStatus = "unavailable"
		record.DisplayReason = displayid.ErrorReason(err)
		return
	}
	if !found {
		record.DisplayStatus = "unavailable"
		record.DisplayReason = "not_allocated"
		return
	}
	record.DisplayStatus = "ok"
	record.DisplayNumber = alias
}

func resolveInstructionDisplay(rootPath string, common *commonFlags, session, value string) (instructionDisplay, displayid.Target, error) {
	kind, _, _, err := displayid.Parse(value)
	if err != nil {
		return instructionDisplay{}, displayid.Target{}, err
	}
	display := loadInstructionDisplay(rootPath, common)
	if display.err != nil {
		return display, displayid.Target{}, display.err
	}
	target, err := display.index.Resolve(kind, value)
	if err != nil {
		return display, displayid.Target{}, err
	}
	if target.Root != display.rootKey {
		targetPath := display.basePath
		if target.Root != "base" {
			targetPath = filepath.Join(display.basePath, target.Root[len("session/"):])
		}
		useRoot := common.rootExplicit() || (session == "" && strings.TrimSpace(os.Getenv(envBaseRoot)) == "")
		remedy := "rerun with --root " + targetPath
		if !useRoot {
			remedy = "rerun without --session"
			if target.Root != "base" {
				remedy = "rerun with --session " + target.Root[len("session/"):]
			}
		}
		return display, target, &displayRouteError{value: value, target: target.Root, remedy: remedy}
	}
	return display, target, nil
}

type displayRouteError struct {
	value  string
	target string
	remedy string
}

func (e *displayRouteError) Error() string {
	return fmt.Sprintf("display alias %s targets %s; %s", e.value, e.target, e.remedy)
}

func instructionDisplayError(value string, err error) error {
	status := displayid.ErrorCode(err)
	reason := displayid.ErrorReason(err)
	var route *displayRouteError
	if errors.As(err, &route) {
		status, reason = "wrong_root", route.target
	}
	if jsonErr := writeJSON(os.Stdout, struct {
		AliasInput   string `json:"alias_input"`
		DisplayState string `json:"display_status"`
		DisplayWhy   string `json:"display_reason"`
	}{AliasInput: value, DisplayState: status, DisplayWhy: reason}); jsonErr != nil {
		return jsonErr
	}
	switch {
	case errors.Is(err, displayid.ErrMalformed):
		return UsageError("instruction ID: %v", err)
	case errors.Is(err, displayid.ErrNotFound):
		return NotFoundError("%v", err)
	case route != nil:
		return ContextMismatchError("%v", err)
	default:
		return ActionRequiredError("display alias is unavailable: %v", err)
	}
}
