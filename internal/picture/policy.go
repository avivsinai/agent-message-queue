package picture

import (
	"maps"
	"regexp"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// StoredReference matches only the canonical agent-facing stored form. Other
// textual uses of "[image:" stay ordinary text.
var StoredReference = regexp.MustCompile(`(?m)^\[image: (agents/([a-z0-9_][a-z0-9_-]*)/remote-files/([A-Za-z0-9][A-Za-z0-9_.-]{0,255}))\]\r?$`)

// RawReference is one parsed canonical body reference.
type RawReference struct {
	Path   string
	Handle string
	Name   string
}

// References returns canonical stored image references in body.
func References(body string) []RawReference {
	matches := StoredReference.FindAllStringSubmatch(body, -1)
	refs := make([]RawReference, 0, len(matches))
	for _, match := range matches {
		refs = append(refs, RawReference{Path: match[1], Handle: match[2], Name: match[3]})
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

// RedactBody removes local paths from public and phone projections while
// preserving the fact that pictures exist.
func RedactBody(body string) string {
	return StoredReference.ReplaceAllString(body, "[picture attached]")
}

// PublicContext removes picture references and digests from a public face.
func PublicContext(context map[string]any) map[string]any {
	if context == nil {
		return nil
	}
	out := maps.Clone(context)
	for key := range out {
		if strings.EqualFold(key, ContextKey) {
			delete(out, key)
		}
	}
	return out
}

// Authorize applies the one image-recipient policy. root and handle are the
// canonical routed destination. A nil root is an unresolved remote destination
// and therefore fails closed only when the message bears images.
func Authorize(root *fsq.DeliveryRoot, handle, body string, attachments int) error {
	count := attachments + len(References(body))
	if count == 0 {
		return nil
	}
	if handle == thread.HumanHandle {
		return nil
	}
	if root == nil {
		return refuse("recipient_unknown", count)
	}
	record, err := agentidentity.ReadPinned(root, handle)
	if err != nil || record.Launch == nil {
		return refuse("recipient_unknown", count)
	}
	model := normalizeModel(record.Launch.Model)
	if model == "" {
		return refuse("recipient_unknown", count)
	}
	// Check the complete provider-qualified ID, never the destination handle.
	if strings.Contains(model, "kimi") || strings.Contains(model, "moonshot") {
		return refuse("recipient_kimi", count)
	}
	if !imageCapableFamily(model) {
		return refuse("recipient_unknown", count)
	}
	return nil
}

func normalizeModel(model string) string {
	model = strings.ToLower(strings.TrimSpace(model))
	if open := strings.LastIndex(model, "["); open > 0 && strings.HasSuffix(model, "]") {
		model = strings.TrimSpace(model[:open])
	}
	return model
}

// imageCapableFamily is a closed allowlist. A new family requires explicit
// evidence that its destination accepts image input; unknown families refuse.
func imageCapableFamily(model string) bool {
	base := model
	if slash := strings.LastIndex(base, "/"); slash >= 0 {
		base = base[slash+1:]
	}
	for _, alias := range []string{"opus", "sonnet", "haiku", "fable", "codex", "o1", "o3", "o4"} {
		if base == alias || strings.HasPrefix(base, alias+"-") || strings.HasPrefix(base, alias+":") {
			return true
		}
	}
	for _, prefix := range []string{"claude-", "gpt-", "gemini-"} {
		if strings.HasPrefix(base, prefix) {
			return true
		}
	}
	return false
}
