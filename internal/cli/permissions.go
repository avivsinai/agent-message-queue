package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/ownerproof"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func runPermissions(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		return printGroupUsage(findCommand("permissions"))
	}
	if len(args) > 1 && (args[1] == "--help" || args[1] == "-h") {
		usage := map[string]string{
			"status": "amq permissions status [--json]",
			"list":   "amq permissions list [--json]",
			"show":   "amq permissions show [--json] <key>",
			"decide": "amq permissions decide <key> block",
			"forget": "amq permissions forget <key>",
			"reset":  "amq permissions reset",
		}[args[0]]
		if usage == "" {
			return UsageError("unknown permissions subcommand %q", args[0])
		}
		fmt.Println(usage)
		return nil
	}
	switch args[0] {
	case "status":
		return runPermissionsStatus(args[1:])
	case "list":
		return runPermissionsList(args[1:])
	case "show":
		return runPermissionsShow(args[1:])
	case "decide":
		return runPermissionsDecide(args[1:])
	case "forget":
		return runPermissionsForget(args[1:])
	case "reset":
		return runPermissionsReset(args[1:])
	default:
		return UsageError("unknown permissions subcommand %q", args[0])
	}
}

func openPermissionsStore() (*permlearn.Store, error) {
	if path := strings.TrimSpace(os.Getenv(envRoot)); path != "" {
		identity, err := fsq.SnapshotDeliveryRoot(path)
		if err != nil {
			return nil, err
		}
		root, err := fsq.OpenDeliveryRoot(path, identity)
		if err != nil {
			return nil, err
		}
		if err := sessionguard.VerifyEnvPinOn(root); err != nil {
			_ = root.Close()
			return nil, err
		}
		return permlearn.StoreFromRoot(root), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return permlearn.OpenStore(home)
}

func permissionJSONArgs(args []string) ([]string, bool) {
	var positional []string
	jsonOutput := false
	for _, arg := range args {
		if arg == "--json" {
			jsonOutput = true
		} else {
			positional = append(positional, arg)
		}
	}
	return positional, jsonOutput
}

func runPermissionsStatus(args []string) error {
	args, jsonOutput := permissionJSONArgs(args)
	if len(args) != 0 {
		return UsageError("usage: amq permissions status [--json]")
	}
	store, err := openPermissionsStore()
	if err != nil {
		return permissionsStatus(false, 0, err, jsonOutput)
	}
	defer func() { _ = store.Close() }()
	records, err := store.List()
	if err != nil {
		// A broken store cannot own the question flow. Keep the kit fallback
		// active while surfacing the local warning.
		return permissionsStatus(false, 0, err, jsonOutput)
	}
	home, homeErr := os.UserHomeDir()
	rootPath, actor := strings.TrimSpace(os.Getenv(envRoot)), strings.TrimSpace(os.Getenv(envMe))
	phoneTarget := ""
	if homeErr == nil {
		name, err := claude.LearningQuestionMailbox(home, rootPath, actor, "")
		if err == nil {
			phoneTarget = name
		}
	}
	ownsQuestions := phoneTarget != ""
	if ownsQuestions && permissionStoreWritable(rootPath) != nil {
		ownsQuestions = false
	}
	return permissionsStatus(ownsQuestions, len(records), nil, jsonOutput)
}

func permissionStoreWritable(rootPath string) error {
	lockFile := filepath.Join(rootPath, "extensions", "permlearn", "state.lock")
	if _, err := os.Lstat(lockFile); err == nil {
		if err := permissionPathWritable(lockFile); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	path := lockFile
	for {
		path = filepath.Dir(path)
		if _, err := os.Lstat(path); err == nil {
			return permissionPathWritable(path)
		} else if !os.IsNotExist(err) {
			return err
		}
		parent := filepath.Dir(path)
		if parent == path {
			return fmt.Errorf("permission learning store has no writable destination")
		}
	}
}

func permissionsStatus(owns bool, records int, warning error, jsonOutput bool) error {
	if jsonOutput {
		row := struct {
			OwnsQuestions bool   `json:"owns_questions"`
			Records       int    `json:"records"`
			Warning       string `json:"warning,omitempty"`
		}{OwnsQuestions: owns, Records: records}
		if warning != nil {
			row.Warning = warning.Error()
		}
		return writeJSON(os.Stdout, row)
	}
	switch {
	case owns:
		fmt.Printf("AMQ owns permission learning questions; %d records\n", records)
	case warning == nil:
		fmt.Printf("AMQ permission learning is record-only; %d records; kit questions remain active\n", records)
	default:
		fmt.Println("AMQ permission learning is unavailable")
	}
	if warning != nil {
		fmt.Fprintf(os.Stderr, "amq permissions: %v\n", warning)
	}
	return nil
}

func runPermissionsList(args []string) error {
	args, jsonOutput := permissionJSONArgs(args)
	if len(args) != 0 {
		return UsageError("usage: amq permissions list [--json]")
	}
	store, err := openPermissionsStore()
	if err != nil {
		fmt.Fprintf(os.Stderr, "amq permissions: %v\n", err)
		return nil
	}
	defer func() { _ = store.Close() }()
	records, err := store.List()
	if err != nil {
		fmt.Fprintf(os.Stderr, "amq permissions: %v\n", err)
		return nil
	}
	if jsonOutput {
		return writeJSON(os.Stdout, records)
	}
	for _, record := range records {
		fmt.Printf("%s\t%s\t%s\n", record.Key, record.Status, permissionSources(record.Sources))
	}
	return nil
}

func permissionSources(sources []permlearn.Source) string {
	parts := make([]string, len(sources))
	for i, source := range sources {
		parts[i] = string(source)
	}
	return strings.Join(parts, ",")
}

func runPermissionsShow(args []string) error {
	args, jsonOutput := permissionJSONArgs(args)
	if len(args) != 1 {
		return UsageError("usage: amq permissions show [--json] <key>")
	}
	store, err := openPermissionsStore()
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	record, err := store.Show(permlearn.PatternKey(args[0]))
	if err != nil {
		return err
	}
	if jsonOutput {
		return writeJSON(os.Stdout, record)
	}
	fmt.Printf("%s\n%s\n%s\n%s\n", record.Key, record.Status, permissionSources(record.Sources), record.Event.Shape)
	if record.Decision != nil {
		fmt.Printf("decision: %s at %s by %s\n", record.Decision.Kind, record.Decision.At.UTC().Format(time.RFC3339), record.Decision.Proof.Channel)
		if record.Decision.AutoAllowRule != "" {
			fmt.Printf("auto-mode rule: %s\n", record.Decision.AutoAllowRule)
			home, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			path, err := claude.AutoModeSettingsPath(home)
			if err != nil {
				return err
			}
			status, err := claude.VerifyAutoAllow(path, record.Decision.AutoAllowRule)
			if err != nil {
				return fmt.Errorf("verify auto-mode rule: %w", err)
			}
			switch {
			case !status.Present:
				fmt.Println("auto-mode: exact rule is not present in user settings")
			case record.Event.Tool == "Bash" && status.ClassifyAllShell:
				fmt.Println("auto-mode: exact rule verified; Bash allow is suspended by autoMode.classifyAllShell")
			default:
				fmt.Println("auto-mode: exact rule verified in user settings; classifier not run")
			}
		}
	}
	return nil
}

func runPermissionsDecide(args []string) error {
	if len(args) != 2 || args[1] != string(permlearn.KindBlock) {
		return UsageError("usage: amq permissions decide <key> block")
	}
	if err := ownerproof.GuardWrite(os.Getenv(envRoot), thread.HumanHandle); err != nil {
		return err
	}
	store, err := openPermissionsStore()
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	record, err := store.Show(permlearn.PatternKey(args[0]))
	if err != nil {
		return err
	}
	alreadyBlocked := false
	if record.Status == permlearn.Decided {
		if record.Decision != nil && record.Decision.Kind == permlearn.KindBlock {
			alreadyBlocked = true
		} else {
			kind := "unknown"
			if record.Decision != nil {
				kind = string(record.Decision.Kind)
			}
			return fmt.Errorf("%s already recorded for %s", kind, record.Key)
		}
	}
	if !alreadyBlocked {
		decision := permlearn.Decision{Key: record.Key, Kind: permlearn.KindBlock,
			At: time.Now().UTC(), Proof: permlearn.OwnerProof{Channel: "terminal"}}
		if err := store.Record(decision); err != nil {
			return err
		}
	}
	record, err = store.Show(record.Key)
	if err != nil {
		return fmt.Errorf("block recorded, but the updated question state could not be read: %w", err)
	}
	if record.Question != nil {
		if err := store.CloseQuestion(*record.Question, "The owner answered in the terminal."); err != nil {
			return fmt.Errorf("block recorded, but the phone question was not closed: %w", err)
		}
	}
	if alreadyBlocked {
		fmt.Printf("Block already recorded for %s\n", record.Key)
		return nil
	}
	fmt.Printf("Recorded block for %s\n", record.Key)
	return nil
}

func runPermissionsForget(args []string) error {
	if len(args) != 1 {
		return UsageError("usage: amq permissions forget <key>")
	}
	if err := ownerproof.GuardWrite(os.Getenv(envRoot), thread.HumanHandle); err != nil {
		return err
	}
	store, err := openPermissionsStore()
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	key := permlearn.PatternKey(args[0])
	record, err := store.Show(key)
	if err != nil {
		return err
	}
	if record.Decision == nil || record.Decision.Kind != permlearn.KindAllow || record.Decision.AutoAllowRule == "" {
		return fmt.Errorf("%s has no applied auto-mode rule", key)
	}
	decision := *record.Decision
	if !decision.Applied && !decision.RuleWritePending {
		fmt.Printf("Auto-mode rule already forgotten for %s\n", key)
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	path, err := claude.AutoModeSettingsPath(home)
	if err != nil {
		return err
	}
	if !decision.RuleAdded {
		if err := store.ForgetAutoAllow(key, decision.AutoAllowRule); err != nil {
			return err
		}
		fmt.Printf("Rule was already present; left unchanged for %s\n", key)
		return nil
	}
	if _, err := claude.RemoveAutoAllow(path, decision.AutoAllowRule); err != nil {
		return err
	}
	status, err := claude.VerifyAutoAllow(path, decision.AutoAllowRule)
	if err != nil {
		return err
	}
	if status.Present {
		return fmt.Errorf("auto-mode rule is still present after removal")
	}
	if err := store.ForgetAutoAllow(key, decision.AutoAllowRule); err != nil {
		return err
	}
	fmt.Printf("Removed auto-mode rule for %s\n", key)
	return nil
}

func runPermissionsReset(args []string) error {
	if len(args) != 0 {
		return UsageError("usage: amq permissions reset")
	}
	if err := ownerproof.GuardWrite(os.Getenv(envRoot), thread.HumanHandle); err != nil {
		return err
	}
	store, err := openPermissionsStore()
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	preserved, err := store.Reset(time.Now())
	if err != nil {
		return err
	}
	if !preserved {
		fmt.Println("Permission learning state is already empty")
		return nil
	}
	fmt.Println("Permission learning state was reset; the previous file was preserved")
	return nil
}
