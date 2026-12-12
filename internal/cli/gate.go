package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/gateconfig"
	"github.com/avivsinai/agent-message-queue/internal/gatefacts"
	"github.com/avivsinai/agent-message-queue/internal/gatelog"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

const maxGateInput = 1 << 20

// gateInput matches the common PreToolUse/tool_call shape. Owner statements
// in stdin are not read as approval decisions.
type gateInput struct {
	Session   string          `json:"session_id"`
	Harness   string          `json:"harness"`
	Cwd       string          `json:"cwd"`
	ToolName  string          `json:"tool_name"`
	ToolInput json.RawMessage `json:"tool_input"`
}

func runGate(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		return printGroupUsage(&CommandInfo{Name: "gate", Summary: "Classify one-way tool calls", Children: gateChildren()})
	}
	switch args[0] {
	case "check":
		return runGateCheck(args[1:], os.Stdin, os.Stdout)
	case "status":
		return runGateStatus(args[1:], os.Stdout)
	default:
		return formatUnknownSubcommand("gate", args[0])
	}
}

func gateChildren() []CommandInfo {
	return []CommandInfo{
		{Name: "check", Summary: "Classify a harness-shaped tool call from stdin as allow, ask, or deny"},
		{Name: "status", Summary: "Report which harnesses have an action-gate adapter"},
	}
}

type gateStatus struct {
	Harness string `json:"harness"`
	Seam    string `json:"pre_tool_seam,omitempty"`
	Adapter bool   `json:"adapter"`
	Reason  string `json:"reason,omitempty"`
}

func runGateStatus(args []string, output io.Writer) error {
	jsonOutput := false
	harness := ""
	fs := flag.NewFlagSet("gate status", flag.ContinueOnError)
	fs.BoolVar(&jsonOutput, "json", false, "Emit JSON output")
	fs.StringVar(&harness, "harness", "", "Report one harness: claude, pi, codex, or agy")
	usage := func() {
		writeUsageTo(output, fs, "amq gate status [--json] [--harness <name>]", "Claude has a PreToolUse adapter; pi has a tool_call adapter. Codex and agy currently have no pre-tool gate hook.")
	}
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	rows := []gateStatus{
		{Harness: "claude", Seam: "PreToolUse", Adapter: true},
		{Harness: "pi", Seam: "tool_call", Adapter: true},
		{Harness: "codex", Reason: "no pre-tool hook; ungated"},
		{Harness: "agy", Reason: "no pre-tool hook; ungated"},
	}
	if harness != "" {
		var selected []gateStatus
		for _, row := range rows {
			if row.Harness == strings.ToLower(harness) {
				selected = append(selected, row)
			}
		}
		if len(selected) == 0 {
			return exitcode.UsageError("unknown harness %q", harness)
		}
		rows = selected
	}
	if jsonOutput {
		return json.NewEncoder(output).Encode(rows)
	}
	for _, row := range rows {
		line := row.Harness + ": "
		if row.Adapter {
			line += "gate adapter available (" + row.Seam + ")"
		} else {
			line += "ungated (" + row.Reason + ")"
		}
		if _, err := fmt.Fprintln(output, line); err != nil {
			return err
		}
	}
	return nil
}

func runGateCheck(args []string, input io.Reader, output io.Writer) error {
	fs := flag.NewFlagSet("gate check", flag.ContinueOnError)
	rootFlag := fs.String("root", os.Getenv(envRoot), "Root directory for the queue policy; without one, use the native user policy")
	ownerChannel := fs.String("owner-channel", "", "Owner channel available to the caller: terminal, buzz, or empty for none")
	cwdFlag := fs.String("cwd", "", "Working directory for facts (default: stdin cwd or current directory)")
	jsonOutput := fs.Bool("json", false, "Emit JSON output (required for harness adapters)")
	usage := usageWithFlags(fs, "amq gate check [--root <root>] [--owner-channel <channel>] --json < tool-call.json",
		"Classify a tool call as allow, ask, or deny using the installed policy. A missing policy is disabled.",
		"The caller supplies owner-channel only when a terminal or verified Buzz channel exists. An agent's prose approval is never interpreted by this command.",
		"Example: amq gate check --owner-channel terminal --json < call.json")
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(input, maxGateInput+1))
	if err != nil {
		return err
	}
	if len(data) > maxGateInput {
		return exitcode.UsageError("tool-call input exceeds 1 MiB")
	}
	var call gateInput
	if err := json.Unmarshal(data, &call); err != nil || call.ToolName == "" || len(call.ToolInput) == 0 {
		return exitcode.UsageError("gate check requires one JSON object with tool_name and tool_input")
	}
	if call.Cwd == "" {
		call.Cwd = *cwdFlag
	}
	if call.Cwd == "" {
		call.Cwd, err = os.Getwd()
		if err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	home, homeErr := os.UserHomeDir()
	logDecision := func(result gate.Result) {
		if homeErr != nil {
			gatelog.Log("", call.ToolName, result)
			return
		}
		gatelog.Log(home, call.ToolName, result)
	}
	policy, err := loadGatePolicy(*rootFlag, flagWasVisited(fs, "root"))
	if err != nil {
		result := gate.Result{Decision: gate.Deny, Reason: err.Error()}
		logDecision(result)
		return writeGateDecision(output, *jsonOutput, result)
	}
	if !policy.Enabled {
		result := gate.Result{Decision: gate.Allow}
		logDecision(result)
		return writeGateDecision(output, *jsonOutput, result)
	}
	repository, err := gatefacts.Discover(ctx, call.Cwd)
	if err != nil {
		result := gate.Result{Decision: gate.Deny, Reason: err.Error()}
		logDecision(result)
		return writeGateDecision(output, *jsonOutput, result)
	}
	channel := *ownerChannel
	decision, _ := gate.Decide(policy, gate.Facts{Session: call.Session, Harness: call.Harness, Cwd: call.Cwd, OwnerChannel: channel, ToolName: call.ToolName, ToolInput: call.ToolInput, Repository: repository})
	logDecision(decision)
	return writeGateDecision(output, *jsonOutput, decision)
}

func loadGatePolicy(path string, explicit bool) (gate.Policy, error) {
	if path == "" {
		if err := sessionguard.VerifyEnvPin(""); err != nil {
			return gate.Policy{}, err
		}
		return gateconfig.Native()
	}
	root := resolveRoot(path)
	if err := guardPinnedSourceContext("gate check", root, false, false, explicit); err != nil {
		return gate.Policy{}, err
	}
	return gateconfig.RootAtPath(root, nil)
}

func writeGateDecision(output io.Writer, jsonOutput bool, result gate.Result) error {
	if jsonOutput {
		return json.NewEncoder(output).Encode(result)
	}
	if result.Decision == gate.Allow {
		return nil
	}
	message := result.Decision
	if result.Reason != "" {
		message += ": " + result.Reason
	}
	_, err := fmt.Fprintln(output, message)
	return err
}
