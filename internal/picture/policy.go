package picture

import (
	"maps"
	"path"
	"regexp"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const canonicalPathPattern = `agents/([a-z0-9_][a-z0-9_-]*)/remote-files/([A-Za-z0-9][A-Za-z0-9_.-]{0,255})`

var canonicalPath = regexp.MustCompile(`^` + canonicalPathPattern + `$`)

// StoredReference matches whole-line relative and legacy absolute references.
var StoredReference = regexp.MustCompile(`(?m)^\[image: ((?:` + canonicalPathPattern + `)|(?:/[^\]\n]+))\]\r?$`)
var displayReference = regexp.MustCompile(`\[image: ([^\]\n]+)\]`)

// RawReference is one parsed stored or legacy reference.
type RawReference struct {
	Path     string
	Handle   string
	Name     string
	Absolute bool

	start int
	end   int
}

// References returns whole-line relative and legacy absolute references.
func References(body string) []RawReference {
	matches := StoredReference.FindAllStringSubmatch(body, -1)
	refs := make([]RawReference, 0, len(matches))
	for _, match := range matches {
		refs = append(refs, RawReference{Path: match[1], Handle: match[2], Name: path.Base(match[1]), Absolute: strings.HasPrefix(match[1], "/")})
	}
	return refs
}

// DisplayReferences parses already-stored references tolerantly. It accepts
// historical inline forms and native path separators. New input admission
// stays on References and its strict whole-line grammar.
func DisplayReferences(body string) []RawReference {
	matches := displayReference.FindAllStringSubmatchIndex(body, -1)
	refs := make([]RawReference, 0, len(matches))
	for _, match := range matches {
		storedPath := body[match[2]:match[3]]
		normalized := strings.ReplaceAll(storedPath, "\\", "/")
		absolute := strings.HasPrefix(normalized, "/") || len(normalized) >= 3 && normalized[1] == ':' && normalized[2] == '/'
		ref := RawReference{Path: storedPath, Name: path.Base(normalized), Absolute: absolute, start: match[0], end: match[1]}
		if canonical := canonicalPath.FindStringSubmatch(normalized); canonical != nil {
			ref.Handle = canonical[1]
		}
		refs = append(refs, ref)
	}
	return refs
}

// ContextCount counts attachment metadata. A malformed non-empty value still
// counts as image-bearing so an unresolved recipient fails closed.
func ContextCount(context map[string]any) int {
	count := 0
	for key, value := range context {
		if !strings.EqualFold(key, ContextKey) || value == nil {
			continue
		}
		switch typed := value.(type) {
		case []Ref:
			count += len(typed)
		case []any:
			count += len(typed)
		default:
			count++
		}
	}
	return count
}

// ValidateContext reserves picture metadata for validated CLI admission.
func ValidateContext(context map[string]any) error {
	for key := range context {
		if strings.EqualFold(key, ContextKey) {
			return refuse("reserved_context", 1)
		}
	}
	return nil
}

// RedactBody removes local paths from public and phone projections while
// preserving the fact that pictures exist. It uses the same tolerant stored
// reference parser as retention.
func RedactBody(body string) string {
	if !strings.Contains(body, "[image: ") {
		return body
	}
	refs := DisplayReferences(body)
	if len(refs) == 0 {
		return body
	}
	var redacted strings.Builder
	last := 0
	for _, ref := range refs {
		redacted.WriteString(body[last:ref.start])
		redacted.WriteString("[picture attached]")
		last = ref.end
	}
	redacted.WriteString(body[last:])
	return redacted.String()
}

// RedactText also matches a reference flattened into a display summary.
func RedactText(text string) string {
	return RedactBody(text)
}

// PublicContext removes picture references and digests from a public face.
func PublicContext(context map[string]any) map[string]any {
	found := false
	for key := range context {
		if strings.EqualFold(key, ContextKey) {
			found = true
			break
		}
	}
	if !found {
		return context
	}
	out := maps.Clone(context)
	for key := range out {
		if strings.EqualFold(key, ContextKey) {
			delete(out, key)
		}
	}
	return out
}

// Authorize admits image-bearing messages only to the owner. The CLI also
// requires the source and destination to be the same physical root. Remote
// aliases are agent destinations until a transfer protocol exists.
func Authorize(handle, body string, attachments int) error {
	count := attachments + len(References(body))
	if count == 0 || handle == thread.HumanHandle {
		return nil
	}
	return refuse("recipient_agent", count)
}
