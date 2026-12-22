package board

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
)

// ClaudeListBinding is an explicit project-local grant to acquire one list.
// Revision prevents an acquisition from using a removed or replaced grant.
type ClaudeListBinding struct {
	Home     string `json:"home"`
	List     string `json:"list"`
	Revision string `json:"revision"`
}

var (
	nativeName         = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	claudeContainerRef = regexp.MustCompile(`^container:[0-9a-f]{12}$`)
)

func ClaudeListKey(home, list string) string {
	b, _ := json.Marshal([]string{home, list})
	return string(b)
}
func CanonicalClaudeList(home, list string) (string, string, error) {
	if !nativeName.MatchString(list) || len(list) > 256 {
		return "", "", errors.New("list ID must use the native sanitized filename alphabet")
	}
	real, err := canonicalClaudeHome(home)
	if err != nil {
		return "", "", err
	}
	return real, ClaudeListKey(real, list), nil
}

func canonicalClaudeHome(home string) (string, error) {
	real, err := filepath.EvalSymlinks(home)
	if err != nil {
		return "", err
	}
	return filepath.Abs(real)
}

const (
	claudeTasksSource   = "claude-tasks"
	claudeHomeRefSource = "claude-home"
)

// opaqueContainerRef publishes a stable identifier for a non-empty native
// container. The ref kind, source kind and NUL separators make the hash input
// unambiguous. The same raw container keeps the same first 12 hexadecimal
// characters in every public representation.
func opaqueContainerRef(source, raw string) Ref {
	const kind = "container"
	sum := sha256.Sum256([]byte(kind + "\x00" + source + "\x00" + raw))
	return Ref{Kind: kind, ID: hex.EncodeToString(sum[:6])}
}

func claudeBindingRef(source, raw string) string {
	if claudeContainerRef.MatchString(raw) {
		return raw
	}
	ref := opaqueContainerRef(source, raw)
	return ref.Kind + ":" + ref.ID
}

func isOpaqueContainerID(raw string) bool {
	if len(raw) != 12 || strings.ToLower(raw) != raw {
		return false
	}
	_, err := hex.DecodeString(raw)
	return err == nil
}

// publicNativeNamespace removes the complete machine-local namespace with an
// install-keyed label while preserving joins across public projections.
func publicNativeNamespace(labelKey []byte, source, namespace string) (string, bool) {
	if suffix, ok := strings.CutPrefix(namespace, source+":"); ok && isOpaqueContainerID(suffix) {
		return namespace, true
	}
	switch source {
	case claudeTasksSource:
		var key [2]string
		if json.Unmarshal([]byte(namespace), &key) != nil || !nativeName.MatchString(key[1]) || len(key[1]) > 256 {
			return namespace, false
		}
	case "codex-goals":
		if strings.TrimSpace(namespace) == "" || hasControl(namespace) {
			return namespace, false
		}
	default:
		return opaqueNativeNamespace(source, namespace)
	}
	return source + ":" + publicContainerRef(labelKey, source, namespace).ID, true
}

// opaqueNativeNamespace removes the complete machine-local namespace. Its
// source prefix keeps the public namespace self-describing, while the opaque
// suffix preserves joins without exposing a config home or list ID.
func opaqueNativeNamespace(source, namespace string) (string, bool) {
	if suffix, ok := strings.CutPrefix(namespace, source+":"); ok && isOpaqueContainerID(suffix) {
		return namespace, true
	}
	switch source {
	case claudeTasksSource:
		var key [2]string
		if json.Unmarshal([]byte(namespace), &key) != nil || !nativeName.MatchString(key[1]) || len(key[1]) > 256 {
			return namespace, false
		}
		return source + ":" + opaqueContainerRef(source, namespace).ID, true
	case "codex-goals":
		if strings.TrimSpace(namespace) == "" || hasControl(namespace) {
			return namespace, false
		}
		return source + ":" + opaqueContainerRef(source, namespace).ID, true
	default:
		return namespace, false
	}
}

// publicContainerAlias rewrites a native alias with the install-keyed public
// namespace while retaining the exact task ID.
func publicContainerAlias(alias string, labelKey []byte) string {
	source, rest, ok := strings.Cut(alias, ":")
	if !ok || source != claudeTasksSource && source != "codex-goals" {
		return opaqueContainerAlias(alias)
	}
	separator := strings.LastIndexByte(rest, ':')
	if separator < 0 || !nativeName.MatchString(rest[separator+1:]) || len(rest[separator+1:]) > 256 {
		return alias
	}
	namespace := rest[:separator]
	if isOpaqueContainerID(namespace) {
		return alias
	}
	namespace, ok = publicNativeNamespace(labelKey, source, namespace)
	if !ok {
		return alias
	}
	return namespace + rest[separator:]
}

func legacyContainerAlias(alias string) (string, bool) {
	source, rest, ok := strings.Cut(alias, ":")
	if !ok || source != claudeTasksSource && source != "codex-goals" {
		return "", false
	}
	separator := strings.LastIndexByte(rest, ':')
	if separator < 0 || isOpaqueContainerID(rest[:separator]) {
		return "", false
	}
	return opaqueContainerAlias(alias), true
}

// opaqueContainerAlias rewrites the exact source:<namespace>:<task-id> form
// produced by nativeAlias. The public namespace includes its source prefix,
// so the resulting alias is source:<opaque>:<task-id>, not a duplicate source.
func opaqueContainerAlias(alias string) string {
	source, rest, ok := strings.Cut(alias, ":")
	if !ok || source != claudeTasksSource && source != "codex-goals" {
		return alias
	}
	separator := strings.LastIndexByte(rest, ':')
	if separator < 0 || !nativeName.MatchString(rest[separator+1:]) || len(rest[separator+1:]) > 256 {
		return alias
	}
	namespace := rest[:separator]
	if isOpaqueContainerID(namespace) {
		return alias
	}
	namespace, ok = opaqueNativeNamespace(source, namespace)
	if !ok {
		return alias
	}
	return namespace + rest[separator:]
}

func nativeAlias(source string, item Item) (string, bool) {
	if item.Namespace == "" || item.Ref.ID == "" || strings.TrimSpace(item.Title) == "" || hasControl(item.Namespace+item.Ref.ID) {
		return "", false
	}
	switch source {
	case "beads":
		if item.Ref.Kind != RefBead || !boardcontract.IsBeadID(item.Ref.ID) {
			return "", false
		}
	case "codex-goals":
		if item.Ref.Kind != "codex-goal" || !ValidHarnessID(item.Ref.ID) || !ValidHarnessID(item.Container) {
			return "", false
		}
	case claudeTasksSource:
		if item.Ref.Kind != "claude-task" || !nativeName.MatchString(item.Ref.ID) {
			return "", false
		}
	default:
		return "", false
	}
	return source + ":" + item.Namespace + ":" + item.Ref.ID, true
}
