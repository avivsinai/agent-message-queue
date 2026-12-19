package cli

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
)

func runInstructionStartNumbering(args []string) error {
	fs := flag.NewFlagSet("instruction start-numbering", flag.ContinueOnError)
	common := addCommonFlags(fs)
	ignoreSessionPinFlag := fs.Bool("ignore-session-pin", false, "With explicit --root, ignore a conflicting AM_SESSION source pin")
	usage := usageWithFlags(fs, "amq instruction start-numbering --me user --json",
		"Start OR and S numbering on an empty base root. Existing owner records require import first.")
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	if err := ownerInstructionFlags(common); err != nil {
		return err
	}
	if err := guardOwnerProofWrite(resolveRoot(common.Root), common.Me); err != nil {
		return err
	}
	if !common.JSON {
		return UsageError("instruction start-numbering requires --json")
	}
	rootPath, root, err := openInstructionRoot(common, "instruction start-numbering", "", *ignoreSessionPinFlag)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := guardOwnerProofWrite(rootPath, common.Me); err != nil {
		return err
	}
	base, err := sessionBaseRoot(rootPath)
	if err != nil {
		return err
	}
	relative, err := filepath.Rel(base, absPath(rootPath))
	if err != nil {
		return err
	}
	if relative != "." {
		return UsageError("instruction start-numbering requires the base root, not a session root")
	}
	admission, err := admitZapGate(root.Base())
	if err != nil {
		return err
	}
	defer admission.Release()
	started, err := instruction.StartNumbering(root)
	if err != nil {
		return ActionRequiredError("instruction start-numbering: %v", err)
	}
	data, err := root.ReadRegularNoFollow(displayid.SidecarPath)
	if err != nil {
		return ActionRequiredError("read initialized display aliases: %v", err)
	}
	var state struct {
		Next map[string]uint64 `json:"next"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return ActionRequiredError("read initialized display aliases: %v", err)
	}
	return writeJSON(os.Stdout, struct {
		Started bool              `json:"started"`
		Next    map[string]uint64 `json:"next"`
	}{Started: started, Next: state.Next})
}
