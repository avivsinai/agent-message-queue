// Package actiongate owns approval state and attempt audit. Command parsing
// and policy decisions remain in the pure internal/gate package.
package actiongate

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gate"
)

const maxToolInputBytes = 1 << 20

// Fingerprint binds an action to the normalized policy, trusted queue scope,
// and verified harness facts. It does not infer queue membership from paths.
// The returned hex strings are a policy revision and exact-step digest.
func Fingerprint(policy gate.Policy, seat string, scope RootScope, facts gate.Facts) (string, string, error) {
	revision, step, _, err := fingerprintParts(policy, seat, scope, facts)
	return revision, step, err
}

// fingerprintParts also hashes just the tool name and canonical input. This
// digest binds a later owner-dialog event without retaining raw tool input.
func fingerprintParts(policy gate.Policy, seat string, scope RootScope, facts gate.Facts) (revision, step, tool string, err error) {
	normalized, err := policy.Normalize()
	if err != nil {
		return "", "", "", err
	}
	canonicalPolicy, err := json.Marshal(normalized)
	if err != nil {
		return "", "", "", err
	}
	revision = hex.EncodeToString(sum(canonicalPolicy))

	if err := scope.validate(); err != nil {
		return "", "", "", fmt.Errorf("invalid queue scope: %w", err)
	}
	seat = strings.TrimSpace(seat)
	if seat == "" {
		seat = NativeActor
	}
	if !validOwnerTuple(seat, scope) {
		return "", "", "", errors.New("queue scope and actor do not describe the same membership")
	}
	if err := fsq.ValidateHandle(seat); err != nil {
		return "", "", "", fmt.Errorf("invalid gate seat: %w", err)
	}
	metadata := []struct{ name, value string }{
		{"session", facts.Session}, {"harness", facts.Harness},
		{"working directory", facts.Cwd}, {"verified worktree", facts.Repository.Worktree}, {"tool", facts.ToolName},
	}
	for _, field := range metadata {
		if field.value == "" {
			return "", "", "", errors.New("gate requires " + field.name)
		}
		if err := boundedText(field.value, 512); err != nil {
			return "", "", "", fmt.Errorf("invalid gate %s: %w", field.name, err)
		}
	}
	if len(facts.ToolName) > 160 || len(facts.Harness) > 80 {
		return "", "", "", errors.New("gate harness or tool name exceeds its bound")
	}
	if !filepath.IsAbs(facts.Cwd) || !filepath.IsAbs(facts.Repository.Worktree) {
		return "", "", "", errors.New("gate requires absolute workspace paths")
	}
	if err := validateRepository(facts.Repository); err != nil {
		return "", "", "", err
	}
	for _, field := range []struct{ name, value string }{
		{"pull request target", facts.PullRequestTarget},
		{"pull request repository", facts.PullRequestRepo},
	} {
		if field.value != "" {
			if err := boundedText(field.value, 512); err != nil {
				return "", "", "", fmt.Errorf("invalid %s: %w", field.name, err)
			}
		}
	}
	if facts.PullRequestHead != "" && (!gate.ValidPullRequestHead(facts.PullRequestHead) || facts.PullRequestTarget == "" || facts.PullRequestRepo == "") {
		return "", "", "", errors.New("invalid pull request identity or head")
	}
	if err := validateResolvedDirectories(facts); err != nil {
		return "", "", "", err
	}
	canonicalInput, err := canonicalObject(facts.ToolInput)
	if err != nil {
		return "", "", "", err
	}
	payload := struct {
		Schema                    int                               `json:"schema"`
		PolicyRevision            string                            `json:"policy_revision"`
		Seat                      string                            `json:"seat"`
		Scope                     RootScope                         `json:"queue_scope"`
		Session                   string                            `json:"session"`
		Harness                   string                            `json:"harness"`
		Worktree                  string                            `json:"verified_worktree"`
		WorkingDirectory          string                            `json:"working_directory"`
		Tool                      string                            `json:"tool_name"`
		Input                     json.RawMessage                   `json:"tool_input"`
		Destination               gate.Repository                   `json:"verified_destination"`
		Checkout                  gate.CheckoutKind                 `json:"checkout_kind,omitempty"`
		Seats                     gate.SeatPresence                 `json:"seat_presence,omitempty"`
		PullRequestTarget         string                            `json:"pull_request_target,omitempty"`
		PullRequestRepo           string                            `json:"pull_request_repo,omitempty"`
		PullRequestHead           string                            `json:"pull_request_head,omitempty"`
		ResolvedDirectories       map[string]gate.ResolvedDirectory `json:"resolved_directories,omitempty"`
		DirectorySnapshotComplete bool                              `json:"directory_snapshot_complete,omitempty"`
	}{2, revision, seat, scope, facts.Session, facts.Harness, filepath.Clean(facts.Repository.Worktree), filepath.Clean(facts.Cwd), facts.ToolName, canonicalInput, facts.Repository, facts.Checkout, facts.Seats, facts.PullRequestTarget, facts.PullRequestRepo, facts.PullRequestHead, facts.ResolvedDirectories, facts.DirectoryResolutionComplete}
	canonical, err := json.Marshal(payload)
	if err != nil {
		return "", "", "", err
	}
	toolSum := sum([]byte("amq-actiongate/tool-v1\x00" + facts.ToolName + "\x00" + string(canonicalInput)))
	return revision, hex.EncodeToString(sum(canonical)), hex.EncodeToString(toolSum), nil
}

func incompleteDirectorySnapshot(facts gate.Facts) bool {
	directories, deletions := gate.PathOperands(facts)
	for _, operand := range directories {
		if operand == "" {
			return true
		}
	}
	return len(directories)+len(deletions) > 0 && !facts.DirectoryResolutionComplete
}

func validateResolvedDirectories(facts gate.Facts) error {
	directories, deletions := gate.PathOperands(facts)
	if len(directories)+len(deletions) == 0 || incompleteDirectorySnapshot(facts) {
		return nil
	}
	if !filepath.IsAbs(facts.Repository.ResolvedWorktree) {
		return errors.New("gate directory evidence is inconsistent")
	}
	for _, operand := range directories {
		key, _, _ := gate.DirectoryResolutionTarget(facts.Cwd, operand)
		resolved, ok := facts.ResolvedDirectories[key]
		if !ok || !filepath.IsAbs(resolved.Logical) || !filepath.IsAbs(resolved.Physical) {
			return errors.New("gate directory evidence is incomplete")
		}
	}
	for _, operand := range deletions {
		key, _, _, _ := gate.DeletionResolutionTarget(facts.Cwd, operand)
		resolved, ok := facts.ResolvedDirectories[key]
		if !ok || !filepath.IsAbs(resolved.Logical) || !filepath.IsAbs(resolved.Physical) {
			return errors.New("gate directory evidence is incomplete")
		}
	}
	return nil
}

func validateRepository(repository gate.Repository) error {
	groups := []map[string]string{repository.Remotes, repository.DefaultBranches}
	for _, group := range groups {
		for name, value := range group {
			if name == "" || value == "" || len(name) > 4096 || len(value) > 4096 || !utf8.ValidString(name) || !utf8.ValidString(value) {
				return errors.New("repository destination metadata is invalid")
			}
		}
	}
	for name := range repository.Tags {
		if name == "" || len(name) > 4096 || !utf8.ValidString(name) {
			return errors.New("repository tag metadata is invalid")
		}
	}
	return nil
}

func sum(data []byte) []byte {
	digest := sha256.Sum256(data)
	return digest[:]
}

func boundedText(value string, maximum int) error {
	if len(value) > maximum || !utf8.ValidString(value) {
		return errors.New("invalid UTF-8 or value exceeds its bound")
	}
	if strings.TrimSpace(value) != value {
		return errors.New("leading or trailing whitespace is not accepted")
	}
	for _, char := range value {
		if unicode.IsControl(char) {
			return errors.New("control characters are not accepted")
		}
	}
	return nil
}

// canonicalObject rejects duplicate fields and preserves exact array order.
// Whitespace and object-field order do not change the action fingerprint.
func canonicalObject(input json.RawMessage) ([]byte, error) {
	if len(input) > maxToolInputBytes {
		return nil, errors.New("tool input exceeds 1 MiB")
	}
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.UseNumber()
	value, err := canonicalValue(decoder, 0)
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		if err == nil {
			return nil, errors.New("tool input has trailing JSON values")
		}
		return nil, fmt.Errorf("invalid tool input: %w", err)
	}
	if _, ok := value.(map[string]any); !ok {
		return nil, errors.New("tool input must be a JSON object")
	}
	return json.Marshal(value)
}

func canonicalValue(decoder *json.Decoder, depth int) (any, error) {
	if depth > 128 {
		return nil, errors.New("tool input is too deeply nested")
	}
	token, err := decoder.Token()
	if err != nil {
		return nil, fmt.Errorf("invalid tool input: %w", err)
	}
	delimiter, ok := token.(json.Delim)
	if !ok {
		return token, nil
	}
	if delimiter != '{' && delimiter != '[' {
		return nil, errors.New("invalid tool input delimiter")
	}
	if delimiter == '{' {
		object := map[string]any{}
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return nil, fmt.Errorf("invalid tool input key: %w", err)
			}
			key := keyToken.(string)
			if _, exists := object[key]; exists {
				return nil, errors.New("tool input contains a duplicate object key")
			}
			value, err := canonicalValue(decoder, depth+1)
			if err != nil {
				return nil, err
			}
			object[key] = value
		}
		if _, err := decoder.Token(); err != nil {
			return nil, fmt.Errorf("invalid tool input object: %w", err)
		}
		return object, nil
	}
	array := make([]any, 0)
	for decoder.More() {
		value, err := canonicalValue(decoder, depth+1)
		if err != nil {
			return nil, err
		}
		array = append(array, value)
	}
	if _, err := decoder.Token(); err != nil {
		return nil, fmt.Errorf("invalid tool input array: %w", err)
	}
	return array, nil
}

func toolDigestFor(toolName string, input json.RawMessage) (string, error) {
	canonical, err := canonicalObject(input)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(sum([]byte("amq-actiongate/tool-v1\x00" + toolName + "\x00" + string(canonical)))), nil
}
