package launch

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

const piAgentDirEnv = "PI_CODING_AGENT_DIR"

type piApprovalDecision struct {
	configDir  string
	trustPath  string
	matchedKey string
	denied     bool
}

// appendPiApproval adds pi's process-local project approval only after an
// operator opt-in. A saved nearest denial wins, and an unreadable trust store
// fails closed. The trust store is never created or changed.
func (adapter *PiAdapter) appendPiApproval(argv []string, request PlanRequest) ([]string, piApprovalDecision, error) {
	if !request.ApprovePi {
		return argv, piApprovalDecision{}, nil
	}
	if piUserTrustOverride(request.BypassArgs) {
		if request.logDecisions && adapter.logf != nil {
			adapter.logf("kept user project-trust flag for %q (seat %q): --approve-pi adds nothing", request.Cwd, request.Handle)
		}
		return argv, piApprovalDecision{}, nil
	}
	decision, err := evaluatePiApproval(request.Cwd, request.EnvOverlay)
	if err != nil {
		return nil, piApprovalDecision{}, err
	}
	adapter.logPiApproval(request, decision, !decision.denied)
	if decision.denied {
		return argv, decision, nil
	}
	return append(argv, "--approve"), decision, nil
}

// piUserTrustOverride reports whether argv already carries Pi's decision.
func piUserTrustOverride(args []string) bool {
	allowed := piBypassArgs()
	for _, arg := range args {
		if _, ok := allowed[arg]; ok {
			return true
		}
	}
	return false
}

// revalidateJournaledPiApproval can only remove approval on replay. It never
// adds approval to a journal whose original plan omitted it.
func (adapter *PiAdapter) revalidateJournaledPiApproval(plan AgentPlan, logDecision bool) (AgentPlan, error) {
	decision, err := evaluatePiApproval(plan.Cwd, plan.EnvOverlay)
	if err != nil {
		return AgentPlan{}, err
	}
	plan.EnvOverlay = pinPiAgentDir(plan.EnvOverlay, decision.configDir)
	if decision.denied {
		plan = removeJournaledPiApproval(plan)
	}
	adapter.logPiApproval(PlanRequest{
		Handle: plan.Handle, Cwd: plan.Cwd, ApprovePi: true, logDecisions: logDecision,
	}, decision, slices.Contains(plan.Argv, "--approve"))
	return plan, nil
}

func removeJournaledPiApproval(plan AgentPlan) AgentPlan {
	argv := make([]string, 0, len(plan.Argv))
	removed := make([]int, 0, 1)
	for i, arg := range plan.Argv {
		if arg == "--approve" {
			removed = append(removed, i)
			continue
		}
		argv = append(argv, arg)
	}
	plan.Argv = argv
	plan.DynamicArgv = slices.Clone(plan.DynamicArgv)
	for i := range plan.DynamicArgv {
		original := plan.DynamicArgv[i].Index
		for _, index := range removed {
			if index < original {
				plan.DynamicArgv[i].Index--
			}
		}
	}
	return plan
}

func (adapter *PiAdapter) logPiApproval(request PlanRequest, decision piApprovalDecision, approved bool) {
	if !request.logDecisions || adapter.logf == nil {
		return
	}
	if approved {
		if decision.matchedKey != "" {
			adapter.logf("added --approve for %q (seat %q): %q entry %q is true", request.Cwd, request.Handle, decision.trustPath, decision.matchedKey)
		} else {
			adapter.logf("added --approve for %q (seat %q): checked %q with no saved project decision", request.Cwd, request.Handle, decision.trustPath)
		}
		return
	}
	if decision.denied {
		adapter.logf("omitted --approve for %q (seat %q): %q entry %q is false", request.Cwd, request.Handle, decision.trustPath, decision.matchedKey)
	}
}

func evaluatePiApproval(cwd string, env map[string]string) (piApprovalDecision, error) {
	raw, ok := env[piAgentDirEnv]
	if !ok {
		raw = os.Getenv(piAgentDirEnv)
	}
	configDir, err := ResolvePiAgentDir(raw)
	if err != nil {
		return piApprovalDecision{}, err
	}
	decision := piApprovalDecision{configDir: configDir, trustPath: filepath.Join(configDir, "trust.json")}
	denied, matchedKey, err := piProjectExplicitlyDenied(cwd, decision.trustPath)
	if err != nil {
		return decision, fmt.Errorf("read pi project trust %q: %w", decision.trustPath, err)
	}
	decision.denied, decision.matchedKey = denied, matchedKey
	return decision, nil
}

func pinPiAgentDir(env map[string]string, configDir string) map[string]string {
	pinned := cloneEnv(env)
	if pinned == nil {
		pinned = make(map[string]string, 1)
	}
	pinned[piAgentDirEnv] = configDir
	return pinned
}

// ResolvePiAgentDir matches pi's normalizePath for environment paths. A
// relative result is refused because AMQ and the seat can have different cwd.
func ResolvePiAgentDir(raw string) (string, error) {
	if raw == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		if home == "" {
			return "", errors.New("home directory is empty")
		}
		return filepath.Join(home, ".pi", "agent"), nil
	}
	normalized := raw
	if normalized == "~" || strings.HasPrefix(normalized, "~/") || runtime.GOOS == "windows" && strings.HasPrefix(normalized, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		if normalized == "~" {
			normalized = home
		} else {
			normalized = filepath.Join(home, normalized[2:])
		}
	} else if strings.HasPrefix(normalized, "file://") {
		parsed, err := url.Parse(normalized)
		if err != nil {
			return "", fmt.Errorf("invalid %s %q: %w", piAgentDirEnv, raw, err)
		}
		if parsed.Host != "" && parsed.Host != "localhost" {
			return "", fmt.Errorf("%s file URL must name a local folder: %q", piAgentDirEnv, raw)
		}
		path := parsed.Path
		if runtime.GOOS == "windows" && len(path) >= 3 && path[0] == '/' && path[2] == ':' {
			path = path[1:]
		}
		normalized = filepath.FromSlash(path)
	}
	if !filepath.IsAbs(normalized) {
		return "", fmt.Errorf("%s must be absolute after expanding ~ and file://: %q", piAgentDirEnv, raw)
	}
	return filepath.Clean(normalized), nil
}

func piProjectExplicitlyDenied(cwd, trustPath string) (bool, string, error) {
	trusted, decided, key, err := PiProjectTrust(cwd, trustPath)
	return decided && !trusted, key, err
}

// PiProjectTrust returns the nearest saved decision for cwd and its key.
func PiProjectTrust(cwd, trustPath string) (trusted, decided bool, matchedKey string, err error) {
	data, err := os.ReadFile(trustPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, false, "", nil
	}
	if err != nil {
		return false, false, "", err
	}
	var entries map[string]*bool
	if err := json.Unmarshal(data, &entries); err != nil {
		return false, false, "", fmt.Errorf("invalid trust store: %w", err)
	}
	if entries == nil {
		return false, false, "", errors.New("invalid trust store: expected an object")
	}
	return PiProjectTrustEntries(cwd, entries)
}

// PiProjectTrustEntries returns the nearest saved decision in an already
// decoded trust store. Resolved spellings and a conflicting denial follow the
// same rules as PiProjectTrust.
func PiProjectTrustEntries(cwd string, entries map[string]*bool) (trusted, decided bool, matchedKey string, err error) {
	if entries == nil {
		return false, false, "", errors.New("invalid trust store: expected an object")
	}
	current, err := resolvedPath(cwd)
	if err != nil {
		return false, false, "", err
	}
	for {
		found := false
		trusted = false
		matchedKey = ""
		for key, decision := range entries {
			if decision == nil {
				continue
			}
			candidate, err := resolvedPath(key)
			if err != nil {
				return false, false, "", err
			}
			if !piTrustPathsEqual(candidate, current) {
				continue
			}
			found, trusted, matchedKey = true, *decision, key
			if !trusted {
				break // A conflicting saved denial always wins.
			}
		}
		if found {
			return trusted, true, matchedKey, nil
		}
		parent := filepath.Dir(current)
		if parent == current {
			return false, false, "", nil
		}
		current = parent
	}
}

func piTrustPathsEqual(left, right string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(left, right)
	}
	return left == right
}
