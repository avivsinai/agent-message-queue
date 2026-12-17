package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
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
	if len(args) > 0 && args[0] == "forget" && !permlearn.AutoAllowConsentEnabled() {
		return UsageError("unknown permissions subcommand %q", args[0])
	}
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
		if args[0] == "decide" {
			fmt.Println()
			fmt.Println("An owner-terminal board also shows Keep blocked on a published permission-learning question.")
			fmt.Println("It records the same block decision and closes the phone question; allow and auto-allow stay on the phone.")
		}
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
			if record.Question == nil {
				return fmt.Errorf("auto-mode decision has no question settings path")
			}
			status, err := claude.VerifyAutoAllowAt(record.Question.SettingsPath, record.Question.SettingsVia, autoAllowRecordIdentity(record), record.Decision.AutoAllowRule)
			if err != nil {
				return fmt.Errorf("verify auto-mode rule: %w", err)
			}
			switch {
			case !status.Present:
				fmt.Println("auto-mode: exact rule is not present in user settings")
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
	_, err = permissionsForget(store, permlearn.PatternKey(args[0]))
	return err
}

func autoAllowRecordIdentity(record permlearn.PatternState) *permlearn.AutoAllowFileIdentity {
	if record.Decision != nil && record.Decision.SettingsIdentity != nil {
		return record.Decision.SettingsIdentity
	}
	return record.Question.SettingsIdentity
}

func permissionsForget(store *permlearn.Store, key permlearn.PatternKey) (permlearn.AutoAllowForgetReason, error) {
	reason := permlearn.AutoAllowForgetNone
	record, err := store.Show(key)
	if err != nil {
		return reason, err
	}
	if record.Decision == nil || record.Decision.Kind != permlearn.KindWrite || record.Decision.AutoAllowRule == "" {
		return reason, fmt.Errorf("%s has no applied auto-mode rule", key)
	}
	decision := *record.Decision
	if decision.AutoAllowForgotten {
		fmt.Printf("Auto-mode rule already forgotten for %s. This pattern will not be asked again while learning state is retained.\n", key)
		return permlearn.AutoAllowForgetAlready, nil
	}
	if record.Question == nil {
		return reason, fmt.Errorf("auto-mode decision has no question settings path")
	}
	registry, err := permlearn.OpenSettingsRuleRegistry(record.Question.SettingsPath)
	if err != nil {
		return reason, err
	}
	defer func() { _ = registry.Close() }()
	reference := store.SettingsRuleReferenceForStore(key)
	removed, err := claude.CommitAutoAllowForgetAt(record.Question.SettingsPath, record.Question.SettingsVia, autoAllowRecordIdentity(record), decision.AutoAllowRule, func() (bool, error) {
		current, err := store.Show(key)
		if err != nil {
			return false, err
		}
		if current.Decision == nil || current.Question == nil || current.Decision.AutoAllowRule != decision.AutoAllowRule ||
			current.Question.SettingsPath != record.Question.SettingsPath || current.Question.SettingsVia != record.Question.SettingsVia {
			return false, permlearn.ErrInvalidDecision
		}
		if current.Decision.AutoAllowForgotten {
			reason = permlearn.AutoAllowForgetAlready
			return false, nil
		}
		if !current.Decision.Applied && !current.Decision.RuleWritePending {
			reason = permlearn.AutoAllowForgetNotWritten
			return false, nil
		}
		remove, currentReason, err := registry.SettingsRuleForgetAction(record.Question.SettingsPath, decision.AutoAllowRule, reference)
		reason = currentReason
		if err == nil && reason == permlearn.AutoAllowForgetUncertain {
			status, verifyErr := claude.VerifyAutoAllowAt(record.Question.SettingsPath, record.Question.SettingsVia, autoAllowRecordIdentity(record), decision.AutoAllowRule)
			if verifyErr != nil {
				return false, verifyErr
			}
			if !status.Present {
				reason = permlearn.AutoAllowForgetNone
			}
		}
		return remove, err
	}, func() error {
		if reason == permlearn.AutoAllowForgetUncertain {
			return nil
		}
		if err := registry.CommitSettingsRuleForget(record.Question.SettingsPath, decision.AutoAllowRule, reference); err != nil {
			return err
		}
		return store.ForgetAutoAllow(key, decision.AutoAllowRule)
	})
	if err != nil {
		return reason, err
	}
	switch {
	case removed:
		fmt.Printf("Removed auto-mode rule for %s.\n", key)
	case reason == permlearn.AutoAllowForgetShared:
		fmt.Println("Rule kept for another project.")
	case reason == permlearn.AutoAllowForgetPreexisting:
		fmt.Println("Pre-existing rule left unchanged.")
	case reason == permlearn.AutoAllowForgetUncertain:
		fmt.Println("Ownership is uncertain; rule left unchanged.")
	case reason == permlearn.AutoAllowForgetNotWritten:
		fmt.Println("AMQ wrote no settings rule for this choice.")
	case reason == permlearn.AutoAllowForgetAlready:
		fmt.Println("Auto-mode rule was already forgotten.")
	default:
		fmt.Println("Exact rule was not present; no settings changed.")
	}
	if reason == permlearn.AutoAllowForgetUncertain {
		fmt.Printf("Forget left %s unchanged so ownership can be reconciled later.\n", key)
	} else {
		fmt.Printf("Permanent forget recorded for %s. This pattern will not be asked again while learning state is retained.\n", key)
	}
	return reason, nil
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
	records, err := store.List()
	if err != nil {
		preserved, resetErr := store.Reset(time.Now())
		if resetErr != nil {
			return resetErr
		}
		if !preserved {
			fmt.Println("Permission learning state is already empty")
		} else {
			fmt.Println("Permission learning state was reset; the previous file was preserved")
		}
		return nil
	}
	keep := map[permlearn.PatternKey]bool{}
	manual := map[string]string{}
	failures := map[string]string{}
	for _, record := range records {
		if record.Decision == nil || record.Decision.AutoAllowRule == "" || record.Decision.AutoAllowForgotten || record.Question == nil {
			continue
		}
		reason, forgetErr := permissionsForget(store, record.Key)
		if forgetErr != nil {
			keep[record.Key] = true
			failures[record.Question.SettingsPath+"\x00"+record.Decision.AutoAllowRule] = record.Question.SettingsPath + "\n  " + record.Decision.AutoAllowRule + "\n  forget: " + forgetErr.Error()
			continue
		}
		if reason == permlearn.AutoAllowForgetUncertain {
			keep[record.Key] = true
			manual[record.Question.SettingsPath+"\x00"+record.Decision.AutoAllowRule] = record.Question.SettingsPath + "\n  " + record.Decision.AutoAllowRule
		}
	}
	preserved, err := store.ResetKeeping(keep, time.Now())
	if err != nil {
		return err
	}
	if !preserved {
		fmt.Println("Permission learning state is already empty")
		return nil
	}
	fmt.Println("Permission learning state was reset; the previous file was preserved")
	if len(failures) > 0 {
		fmt.Println("Forget could not run; these records were kept:")
		keys := make([]string, 0, len(failures))
		for key := range failures {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			fmt.Println(failures[key])
		}
	}
	if len(manual) > 0 {
		fmt.Println("Manual cleanup is still required; these records were kept:")
		keys := make([]string, 0, len(manual))
		for key := range manual {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			fmt.Println(manual[key])
		}
		fmt.Println("Remove the uncertain rules by hand, then run amq permissions reset again.")
	}
	return nil
}
