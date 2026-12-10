package board

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"strings"
)

// ClaudeListBinding is an explicit project-local grant to acquire one list.
// Revision prevents an acquisition from using a removed or replaced grant.
type ClaudeListBinding struct {
	Home     string `json:"home"`
	List     string `json:"list"`
	Revision string `json:"revision"`
}

var nativeName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func ClaudeListKey(home, list string) string {
	b, _ := json.Marshal([]string{home, list})
	return string(b)
}
func CanonicalClaudeList(home, list string) (string, string, error) {
	if !nativeName.MatchString(list) || len(list) > 256 {
		return "", "", errors.New("list ID must use the native sanitized filename alphabet")
	}
	real, err := filepath.EvalSymlinks(home)
	if err != nil {
		return "", "", err
	}
	real, err = filepath.Abs(real)
	if err != nil {
		return "", "", err
	}
	return real, ClaudeListKey(real, list), nil
}

const claudeTasksSource = "claude-tasks"

// opaqueContainerRef publishes a stable identifier for a non-empty native
// container. The ref kind, source kind and NUL separators make the hash input
// unambiguous. The same raw container keeps the same first 12 hexadecimal
// characters in every public representation.
func opaqueContainerRef(source, raw string) Ref {
	const kind = "container"
	sum := sha256.Sum256([]byte(kind + "\x00" + source + "\x00" + raw))
	return Ref{Kind: kind, ID: hex.EncodeToString(sum[:6])}
}

// opaqueClaudeNamespace rewrites the list part of the source's two-value
// key. It preserves the home part already present in public source facts.
// This is pure projection: no path lookup or native acquisition is repeated.
func opaqueClaudeNamespace(namespace string) (string, bool) {
	var key [2]string
	if json.Unmarshal([]byte(namespace), &key) != nil || !nativeName.MatchString(key[1]) || len(key[1]) > 256 {
		return namespace, false
	}
	key[1] = opaqueContainerRef(claudeTasksSource, key[1]).ID
	return ClaudeListKey(key[0], key[1]), true
}

// opaqueContainerAlias rewrites the exact claude-tasks:<list-key>:<task-id>
// form produced by nativeAlias. Unrelated and unrecognized aliases are left
// unchanged instead of being interpreted as a native identity.
func opaqueContainerAlias(alias string) string {
	source, rest, ok := strings.Cut(alias, ":")
	if !ok || source != claudeTasksSource {
		return alias
	}
	separator := strings.LastIndexByte(rest, ':')
	if separator < 0 || !nativeName.MatchString(rest[separator+1:]) || len(rest[separator+1:]) > 256 {
		return alias
	}
	namespace, ok := opaqueClaudeNamespace(rest[:separator])
	if !ok {
		return alias
	}
	return source + ":" + namespace + rest[separator:]
}

func nativeAlias(source string, item Item) (string, bool) {
	if item.Namespace == "" || item.Ref.ID == "" || strings.TrimSpace(item.Title) == "" || hasControl(item.Namespace+item.Ref.ID) {
		return "", false
	}
	switch source {
	case "beads":
		if item.Ref.Kind != RefBead || !beadShapeRe.MatchString(item.Ref.ID) {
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
