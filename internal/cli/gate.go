package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/gateconfig"
	"github.com/avivsinai/agent-message-queue/internal/gatefacts"
	"github.com/avivsinai/agent-message-queue/internal/gatelog"
	"github.com/avivsinai/agent-message-queue/internal/route"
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

type gateStatus = gate.HarnessStatus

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
	rows := gate.HarnessStatuses()
	if harness != "" {
		row, ok := gate.StatusForHarness(harness)
		if !ok {
			return exitcode.UsageError("unknown harness %q", harness)
		}
		rows = []gate.HarnessStatus{row}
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
	policy, queueScope, err := loadGatePolicyAndScope(*rootFlag, flagWasVisited(fs, "root"))
	if err != nil {
		result := gate.Result{Decision: gate.Deny, Reason: err.Error()}
		logDecision(result)
		return writeGateDecision(output, *jsonOutput, result)
	}
	if !policy.Enabled {
		return writeGateDecision(output, *jsonOutput, gate.Result{Decision: gate.Allow})
	}
	facts := gate.Facts{Session: call.Session, Harness: call.Harness, Cwd: call.Cwd, OwnerChannel: *ownerChannel, ToolName: call.ToolName, ToolInput: call.ToolInput}
	repository, err := gatefacts.DiscoverForCall(ctx, policy, facts)
	if err != nil {
		result := gate.Result{Decision: gate.Deny, Reason: err.Error()}
		logDecision(result)
		return writeGateDecision(output, *jsonOutput, result)
	}
	facts.Repository = repository
	facts, err = gatefacts.PrepareSharedCheckout(ctx, call.Cwd, policy, facts, queueScope)
	if err != nil {
		result := gate.Result{Decision: gate.Deny, Action: "invalid_tool_input", Reason: err.Error()}
		logDecision(result)
		return writeGateDecision(output, *jsonOutput, result)
	}
	decision, _ := gate.Decide(policy, facts)
	logDecision(decision)
	return writeGateDecision(output, *jsonOutput, decision)
}

func loadGatePolicy(path string, explicit bool) (gate.Policy, error) {
	policy, _, err := loadGatePolicyAndScope(path, explicit)
	return policy, err
}

func loadGatePolicyAndScope(path string, explicit bool) (gate.Policy, gatefacts.QueueScope, error) {
	if path == "" {
		if err := sessionguard.VerifyEnvPin(""); err != nil {
			return gate.Policy{}, gatefacts.QueueScope{}, err
		}
		policy, err := gateconfig.Native()
		return policy, gatefacts.QueueScope{}, err
	}
	root := resolveRoot(path)
	if err := guardPinnedSourceContext("gate check", root, false, false, explicit); err != nil {
		return gate.Policy{}, gatefacts.QueueScope{}, err
	}
	policy, agents, agentsErr, err := gateconfig.RootAtPathWithAgents(root, nil)
	if err != nil {
		return gate.Policy{}, gatefacts.QueueScope{}, err
	}
	scope := gatefacts.QueueScope{Queue: true, Agents: agents, AgentsKnown: agentsErr == nil, Err: agentsErr}
	base := (route.Walker{}).ClassifyRoot(root)
	if base != "" && base != root {
		scope.ReadBase = func() ([]string, bool, error) {
			_, baseAgents, baseAgentsErr, baseErr := gateconfig.RootAtPathWithAgents(base, nil)
			return baseAgents, baseAgentsErr == nil && baseErr == nil, errors.Join(baseErr, baseAgentsErr)
		}
	}
	return policy, scope, nil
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
