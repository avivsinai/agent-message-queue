package format

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/jsonkeys"
)

// DecisionKey is the header context key that carries the options of a
// question to the owner.
const DecisionKey = "decision"

// DecisionSettingsConsentSummaryPrefix marks the one option whose signed text
// must carry an exact rule and final settings identity.
const DecisionSettingsConsentSummaryPrefix = "Remember and write this user-wide rule: "

// DecisionWriteSummaryMax is the deployed-reader limit every writer enforces.
// SHORTCUT: raise this to the consent limit after deployed readers accept longer summaries.
const DecisionWriteSummaryMax = 200

// Limits of a decision object. Every limit counts Unicode code points, so a
// combining sequence or an emoji can use several.
const (
	decisionMinOptions        = 2
	decisionMaxOptions        = 6
	decisionLabelMax          = 40
	decisionSummaryMax        = DecisionWriteSummaryMax
	decisionConsentSummaryMax = 2300
	decisionPointsMax         = 5
	decisionPointMax          = 120
	decisionIfLaterMax        = 200
	decisionWhyMax            = 300
	decisionUndoMax           = 200
	decisionTaskRefMax        = 64
	decisionContextPath       = "context." + DecisionKey
)

// TaskRefKey is the header context key that names the task a question or a
// decision record is about. It sits beside DecisionKey, not inside it. The
// value is data: a reader matches it by exact equality against the ids of
// the tasks it actually has; a syntactic match alone never proves the task
// exists.
const TaskRefKey = "task_ref"

// Door values: whether what the decision changes can be undone.
const (
	DoorTwoWay = "two-way"
	DoorOneWay = "one-way"
)

// Decision effects tell interactive clients whether an answer is a denial.
// Other and empty effects are unknown and must not enable destructive flushing.
const (
	DecisionEffectAllow = "allow"
	DecisionEffectDeny  = "deny"
)

// Decision is one decision a question asks for: its options, the option the
// sender recommends, whether work waits on it, and what happens if the
// answer comes later. Door names what the decision changes (two-way can be
// undone, one-way cannot); a record of the option taken carries Decided.
type Decision struct {
	Options     []DecisionOption `json:"options"`
	Recommended string           `json:"recommended,omitempty"`
	Blocking    bool             `json:"blocking"`
	IfLater     string           `json:"if_later,omitempty"`
	Door        string           `json:"door,omitempty"`
	Decided     string           `json:"decided,omitempty"`
	// Why is the reason the recommendation is what it is; a question to the
	// owner gives it. It is refused when Recommended is absent or empty.
	Why string `json:"why,omitempty"`
	// Undo says how the recorded decision is reversed. A record may carry
	// it; a question may not.
	Undo string `json:"undo,omitempty"`
}

// IsOneWayDoor reports whether the decision names a one-way door.
func (d Decision) IsOneWayDoor() bool { return d.Door == DoorOneWay }

// DecisionOption is one answer the owner can give.
type DecisionOption struct {
	Label   string   `json:"label"`
	Effect  string   `json:"effect,omitempty"`
	Summary string   `json:"summary,omitempty"`
	Pros    []string `json:"pros,omitempty"`
	Cons    []string `json:"cons,omitempty"`
}

// IsControl reports C0, DEL, C1, and the Unicode line and paragraph
// separators: the characters no copy command or terminal line may carry.
func IsControl(r rune) bool {
	return r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == 0x2028 || r == 0x2029
}

// IsBidiControl reports the Unicode bidi controls: the override, embedding
// and isolate characters (U+202A–U+202E, U+2066–U+2069), plus the Arabic
// letter mark, and the left-to-right and right-to-left marks (U+061C,
// U+200E, U+200F). They change the visible order or direction of text
// without appearing, so a label's visible choice could differ from its
// exact value.
func IsBidiControl(r rune) bool {
	return unicode.Is(unicode.Bidi_Control, r)
}

var jsonIndexRe = regexp.MustCompile(`\.(\d+)`)

// jsonKindName names a decoded Go kind in JSON terms.
func jsonKindName(k reflect.Kind) string {
	switch k {
	case reflect.String:
		return "text"
	case reflect.Bool:
		return "true or false"
	case reflect.Slice, reflect.Array:
		return "a list"
	case reflect.Struct, reflect.Map:
		return "an object"
	}
	return "another type"
}

// decisionContractKeys are the keys a decision object may carry, all lower
// case, with the JSON type each must have. Any other key — unknown, or a
// case variant of a known one — is refused: the struct decoder would accept
// a case variant silently, and two spellings of one field is not a
// contract.
var decisionContractKeys = map[string]string{
	"options":     "list",
	"recommended": "text",
	"blocking":    "bool",
	"if_later":    "text",
	"door":        "text",
	"decided":     "text",
	"why":         "text",
	"undo":        "text",
}

// decisionOptionContractKeys are the keys an option object may carry, with
// the JSON type each must have.
var decisionOptionContractKeys = map[string]string{
	"label":   "text",
	"effect":  "text",
	"summary": "text",
	"pros":    "text-list",
	"cons":    "text-list",
}

// checkDecisionObject enforces the contract at the JSON boundary, before
// any struct decode: every key is a known contract key spelled exactly in
// lower case, every value has the contract's JSON type, and no value is
// null. The same checks run on every option object and on every element of
// its pros and cons, so the struct decoder's case folding and zero-value
// folding of null never reach a field. A map decode has already folded
// duplicate keys, so duplicates are refused earlier, on the raw bytes, by
// ParseContextStrict.
func checkDecisionObject(object map[string]any) error {
	if err := checkContractObject(decisionContextPath, decisionContractKeys, object); err != nil {
		return err
	}
	options, ok := object["options"].([]any)
	if !ok {
		return nil
	}
	for i, raw := range options {
		option, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("%s.options[%d]: want an object", decisionContextPath, i)
		}
		path := fmt.Sprintf("%s.options[%d]", decisionContextPath, i)
		if err := checkContractObject(path, decisionOptionContractKeys, option); err != nil {
			return err
		}
		for _, side := range []string{"pros", "cons"} {
			points, ok := option[side].([]any)
			if !ok {
				continue
			}
			for j, point := range points {
				if _, isText := point.(string); !isText {
					return fmt.Errorf("%s.%s[%d]: want text, got %s", path, side, j, jsonValueName(point))
				}
			}
		}
	}
	return nil
}

// checkContractObject applies the shared key checks to one JSON object: a
// key must be in the contract spelled exactly in lower case, its value must
// have the contract's JSON type, and no value is null.
func checkContractObject(path string, contract map[string]string, object map[string]any) error {
	// Both walks name the first offending key in sorted order: a refusal
	// that names a different key on each run reads as chance, not rule.
	keys := make([]string, 0, len(contract))
	for key := range contract {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		want := contract[key]
		value, present := object[key]
		if !present {
			continue
		}
		got := jsonValueName(value)
		if jsonTypeName(got) == want || want == "text-list" && got == "a list" {
			continue
		}
		return fmt.Errorf("%s.%s: want %s, got %s", path, key, decisionWantWord(want), got)
	}
	unknown := make([]string, 0, len(object))
	for key := range object {
		if _, known := contract[key]; !known {
			unknown = append(unknown, key)
		}
	}
	sort.Strings(unknown)
	for _, key := range unknown {
		return fmt.Errorf("%s.%s: unknown field", path, key)
	}
	return nil
}

// jsonTypeName folds a display name back to its contract word, so the type
// comparison and the refusal text share one vocabulary.
func jsonTypeName(got string) string {
	switch got {
	case "text":
		return "text"
	case "true or false":
		return "bool"
	case "a list":
		return "list"
	default:
		return ""
	}
}

// jsonValueName names a decoded JSON value the refusal shows the owner.
func jsonValueName(value any) string {
	switch value.(type) {
	case string:
		return "text"
	case bool:
		return "true or false"
	case []any:
		return "a list"
	case nil:
		return "null"
	default:
		return "another type"
	}
}

func decisionWantWord(want string) string {
	switch want {
	case "text":
		return "text"
	case "bool":
		return "true or false"
	default:
		return "a list"
	}
}

// ParseContextStrict parses a raw --context JSON object with duplicate-key
// detection and returns the decoded map. JSON's map decode silently keeps
// the last of two duplicate keys; the contract refuses them. Use it on
// writer input, where the raw bytes still exist.
func ParseContextStrict(data []byte) (map[string]any, error) {
	if err := findDuplicateKeys(data); err != nil {
		return nil, fmt.Errorf("parse context JSON: %w", err)
	}
	var result map[string]any
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("parse context JSON: %w", err)
	}
	return result, nil
}

// FirstDuplicateContextKey walks raw header JSON and names the first
// repeated key's path inside the context the decoder would fill
// Header.Context from, empty when the context is clean or absent. The
// decoder matches a struct field case-insensitively and the last matching
// member wins, so more than one member whose key equals "context" under
// that matching makes the context ambiguous as a whole: the error names
// "context" and no member is walked. Exactly one such member, in any
// case, is walked for repeated keys as today. A duplicate of an unrelated
// envelope key is not attributed to context. The read path records the
// fact on the header it decodes; the write path refuses outright.
func FirstDuplicateContextKey(headerBytes []byte) string {
	dec := json.NewDecoder(bytes.NewReader(headerBytes))
	tok, err := dec.Token()
	if err != nil {
		return ""
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return ""
	}
	var contextPath string
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return ""
		}
		key, _ := keyTok.(string)
		isContext := strings.EqualFold(key, "context")
		if isContext && contextPath != "" {
			// A second member the decoder folds into Header.Context: which
			// one won cannot be known from the raw bytes, so the context is
			// ambiguous before any walk.
			return "context"
		}
		if isContext {
			contextPath = key
		}
		tok, err := dec.Token()
		if err != nil {
			return ""
		}
		if delim, ok := tok.(json.Delim); !ok || delim != '{' {
			// The context member is not an object: the decoder consumes
			// nothing of it, so there is nothing to walk.
			continue
		}
		if !isContext {
			continue
		}
		if hit := firstDuplicatePath(dec, "context"); hit != "" {
			return hit
		}
		// firstDuplicatePath consumed only the members; close the object.
		if _, err := dec.Token(); err != nil {
			return ""
		}
	}
	return ""
}

func firstDuplicatePath(dec *json.Decoder, prefix string) string {
	seen := map[string]bool{}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return ""
		}
		key, _ := keyTok.(string)
		if seen[key] {
			return pathJoin(prefix, key)
		}
		seen[key] = true
		tok, err := dec.Token()
		if err != nil {
			return ""
		}
		delim, ok := tok.(json.Delim)
		if !ok {
			continue
		}
		switch delim {
		case '{':
			if hit := firstDuplicatePath(dec, pathJoin(prefix, key)); hit != "" {
				return hit
			}
			if _, err := dec.Token(); err != nil {
				return ""
			}
		case '[':
			if hit := firstDuplicateInArray(dec, pathJoin(prefix, key)); hit != "" {
				return hit
			}
			if _, err := dec.Token(); err != nil {
				return ""
			}
		}
	}
	return ""
}

func firstDuplicateInArray(dec *json.Decoder, prefix string) string {
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return ""
		}
		delim, ok := tok.(json.Delim)
		if !ok {
			continue
		}
		switch delim {
		case '{':
			if hit := firstDuplicatePath(dec, prefix); hit != "" {
				return hit
			}
			if _, err := dec.Token(); err != nil {
				return ""
			}
		case '[':
			if hit := firstDuplicateInArray(dec, prefix); hit != "" {
				return hit
			}
			if _, err := dec.Token(); err != nil {
				return ""
			}
		}
	}
	return ""
}

// DecisionNotValidSentence is the one sentence every face prints for a
// request whose decision block breaks the contract: the path, the reason,
// and where the owner answers. The board's text view and page print it
// with no prefix, so both faces carry the same words by construction.
func DecisionNotValidSentence(path, reason string) string {
	return "Its decision block is not valid (" + path + ": " + reason + "). Answer in the thread."
}

// ContextKeyRepeatsSentence is the one sentence every face prints for a
// message whose raw context repeated a key. The CLI's read, drain and
// thread call it, and the board's ask pages call ContextKeyRepeats, so
// both faces carry the same words by construction. The CLI's read, drain and
// thread call it, and the board's ask pages call ContextKeyRepeats, so
// both faces carry the same words by construction.
func ContextKeyRepeatsSentence(path string) string {
	return "Context is not valid: it repeats the key " + path + "."
}

func pathJoin(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}

// findDuplicateKeys walks raw JSON and refuses any object that spells one
// key twice. JSON permits duplicates; this contract does not.
func findDuplicateKeys(data []byte) error {
	return rejectDuplicateKeys(data, "context", false)
}

// RejectDuplicateJSONKeysFold refuses exact and Unicode-case-folded duplicate
// keys throughout one JSON object. path is the root used in the error, such as
// "$" for a standalone document. An empty path reports keys without a prefix.
func RejectDuplicateJSONKeysFold(data []byte, path string) error {
	return rejectDuplicateKeys(data, path, true)
}

func rejectDuplicateKeys(data []byte, path string, fold bool) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	policy := jsonkeys.JSONKeyPolicy{Path: path, ObjectOnly: true}
	if fold {
		policy.FoldKey = foldJSONKey
	}
	return jsonkeys.WalkJSONKeys(dec, policy)
}

// foldJSONKey returns the Unicode simple-fold identity used by encoding/json's
// struct field matching. Equal-fold keys have the same result.
func foldJSONKey(key string) string {
	var folded strings.Builder
	folded.Grow(len(key))
	for _, r := range key {
		for next := unicode.SimpleFold(r); next > r; next = unicode.SimpleFold(r) {
			r = next
		}
		folded.WriteRune(r)
	}
	return folded.String()
}

// ParseDecision reads context.decision. ok is false when the key is absent.
// A present value that breaks the shape is an error that names the field;
// writers refuse it and readers treat the message as a plain question.
func ParseDecision(context map[string]any) (Decision, bool, error) {
	raw, ok := context[DecisionKey]
	if !ok {
		return Decision{}, false, nil
	}
	object, isObject := raw.(map[string]any)
	if !isObject {
		return Decision{}, true, fmt.Errorf("%s: want an object", decisionContextPath)
	}
	if err := checkDecisionObject(object); err != nil {
		return Decision{}, true, err
	}
	// Presence and emptiness are separate facts a struct decode loses: a
	// key set to null, "" or blank is refused, not folded into "absent".
	for _, key := range []string{"why", "undo"} {
		if s, present := object[key]; present && strings.TrimSpace(s.(string)) == "" {
			return Decision{}, true, fmt.Errorf("%s.%s: want a non-empty string or an absent key", decisionContextPath, key)
		}
	}
	for _, key := range []string{"door", "decided", "recommended", "if_later"} {
		if s, present := object[key]; present && s.(string) == "" {
			return Decision{}, true, fmt.Errorf("%s.%s: want a non-empty string or an absent key", decisionContextPath, key)
		}
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return Decision{}, true, fmt.Errorf("%s: %w", decisionContextPath, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var d Decision
	if err := dec.Decode(&d); err != nil {
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			field := jsonIndexRe.ReplaceAllString(typeErr.Field, "[$1]")
			return Decision{}, true, fmt.Errorf("%s.%s: want %s, got %s", decisionContextPath, field, jsonKindName(typeErr.Type.Kind()), typeErr.Value)
		}
		return Decision{}, true, fmt.Errorf("%s: %s", decisionContextPath, strings.TrimPrefix(err.Error(), "json: "))
	}
	if err := d.validate(); err != nil {
		return Decision{}, true, err
	}
	return d, true, nil
}

// ValidateOwnerQuestionGuidance applies an opted-in queue's write policy.
// ParseDecision stays unchanged so released messages remain readable.
func ValidateOwnerQuestionGuidance(context map[string]any) error {
	decision, ok, err := ParseDecision(context)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%s: an owner question needs options, pros and cons, a recommendation and why", decisionContextPath)
	}
	if strings.TrimSpace(decision.Recommended) == "" {
		return fmt.Errorf("%s.recommended: name the recommended option", decisionContextPath)
	}
	if strings.TrimSpace(decision.Why) == "" {
		return fmt.Errorf("%s.why: explain the recommendation", decisionContextPath)
	}
	for i, option := range decision.Options {
		for _, list := range []struct {
			name   string
			points []string
		}{{"pros", option.Pros}, {"cons", option.Cons}} {
			if !slices.ContainsFunc(list.points, func(point string) bool { return strings.TrimSpace(point) != "" }) {
				return fmt.Errorf("%s.options[%d].%s: add at least one non-empty entry", decisionContextPath, i, list.name)
			}
		}
	}
	return nil
}

// ValidateDecisionForWrite applies the rules that cannot be imposed on old
// messages at read time. Other decision validation remains in ParseDecision.
func ValidateDecisionForWrite(context map[string]any) error {
	decision, ok, err := ParseDecision(context)
	if err != nil || !ok {
		return err
	}
	// Released readers refuse an unknown option key. Writers keep effect off
	// until those readers accept it, so this refusal matches theirs.
	options, _ := context[DecisionKey].(map[string]any)["options"].([]any)
	for i, raw := range options {
		if _, present := raw.(map[string]any)["effect"]; present {
			return fmt.Errorf("%s.options[%d].effect: unknown field", decisionContextPath, i)
		}
	}
	for i, option := range decision.Options {
		summaryMax := DecisionWriteSummaryMax
		if strings.HasPrefix(option.Summary, DecisionSettingsConsentSummaryPrefix) {
			summaryMax = decisionConsentSummaryMax
		}
		if utf8.RuneCountInString(option.Summary) > summaryMax {
			return fmt.Errorf("%s.options[%d].summary: longer than %d code points", decisionContextPath, i, summaryMax)
		}
		if strings.ContainsFunc(option.Summary, IsControl) {
			return fmt.Errorf("%s.options[%d].summary: contains a control character", decisionContextPath, i)
		}
	}
	return nil
}

func (d Decision) validate() error {
	if n := len(d.Options); n < decisionMinOptions || n > decisionMaxOptions {
		return fmt.Errorf("%s.options: want %d to %d options, got %d", decisionContextPath, decisionMinOptions, decisionMaxOptions, n)
	}
	// Labels are unique by their simple lower-case keys, no normalization:
	// released readers refuse "Stay" beside "stay", so a message this build
	// accepted would read as not valid on every one of them. Matching
	// recommended, decided or a submitted option against a stored label
	// stays byte for byte; this is not case folding: σ and ς keys differ.
	labels := map[string]bool{}
	folded := map[string]bool{}
	for i, o := range d.Options {
		field := fmt.Sprintf("%s.options[%d]", decisionContextPath, i)
		summaryMax := decisionSummaryMax
		if strings.HasPrefix(o.Summary, DecisionSettingsConsentSummaryPrefix) {
			summaryMax = decisionConsentSummaryMax
		}
		switch {
		case strings.TrimSpace(o.Label) == "":
			return fmt.Errorf("%s.label: empty", field)
		case strings.TrimSpace(o.Label) != o.Label:
			return fmt.Errorf("%s.label: starts or ends with white space", field)
		case utf8.RuneCountInString(o.Label) > decisionLabelMax:
			return fmt.Errorf("%s.label: longer than %d code points", field, decisionLabelMax)
		case strings.ContainsFunc(o.Label, IsControl):
			return fmt.Errorf("%s.label: contains a control character", field)
		case strings.ContainsFunc(o.Label, IsBidiControl):
			return fmt.Errorf("%s.label: contains a bidi control character", field)
		case strings.HasPrefix(o.Label, "-") || strings.HasPrefix(o.Label, "@"):
			// The label is the body argument of its answer command, where a
			// leading - or @ reads stdin or a file.
			return fmt.Errorf("%s.label: starts with - or @", field)
		case labels[o.Label]:
			return fmt.Errorf("%s.label: %q repeats an earlier label", field, o.Label)
		case folded[strings.ToLower(o.Label)]:
			return fmt.Errorf("%s.label: %q repeats an earlier label", field, o.Label)
		case utf8.RuneCountInString(o.Summary) > summaryMax:
			return fmt.Errorf("%s.summary: longer than %d code points", field, summaryMax)
		}
		labels[o.Label] = true
		folded[strings.ToLower(o.Label)] = true
		for _, list := range []struct {
			name   string
			points []string
		}{{"pros", o.Pros}, {"cons", o.Cons}} {
			name, points := list.name, list.points
			if len(points) > decisionPointsMax {
				return fmt.Errorf("%s.%s: more than %d entries", field, name, decisionPointsMax)
			}
			for j, p := range points {
				if utf8.RuneCountInString(p) > decisionPointMax {
					return fmt.Errorf("%s.%s[%d]: longer than %d code points", field, name, j, decisionPointMax)
				}
			}
		}
	}
	if d.Recommended != "" && !labels[d.Recommended] {
		return fmt.Errorf("%s.recommended: %q is not one of the option labels", decisionContextPath, d.Recommended)
	}
	if utf8.RuneCountInString(d.IfLater) > decisionIfLaterMax {
		return fmt.Errorf("%s.if_later: longer than %d code points", decisionContextPath, decisionIfLaterMax)
	}
	if d.Why != "" && d.Recommended == "" {
		return fmt.Errorf("%s.why: a reason needs a recommended option; add recommended or drop why", decisionContextPath)
	}
	if utf8.RuneCountInString(d.Why) > decisionWhyMax {
		return fmt.Errorf("%s.why: longer than %d code points", decisionContextPath, decisionWhyMax)
	}
	if strings.ContainsFunc(d.Why, IsControl) {
		return fmt.Errorf("%s.why: holds a control character", decisionContextPath)
	}
	if d.Undo != "" {
		if utf8.RuneCountInString(d.Undo) > decisionUndoMax {
			return fmt.Errorf("%s.undo: longer than %d code points", decisionContextPath, decisionUndoMax)
		}
		if strings.ContainsFunc(d.Undo, IsControl) {
			return fmt.Errorf("%s.undo: holds a control character", decisionContextPath)
		}
		if d.Decided == "" {
			return fmt.Errorf("%s.undo: only a record (decided) says how to undo it", decisionContextPath)
		}
	}
	switch d.Door {
	case "":
	case DoorTwoWay, DoorOneWay:
	default:
		return fmt.Errorf("%s.door: want %s or %s, got %q", decisionContextPath, DoorTwoWay, DoorOneWay, d.Door)
	}
	if d.Door == DoorOneWay && !d.Blocking {
		return fmt.Errorf("%s: a one-way door is always blocking; set %s.blocking to true", decisionContextPath, decisionContextPath)
	}
	if d.Decided != "" && !labels[d.Decided] {
		return fmt.Errorf("%s.decided: %q is not one of the option labels", decisionContextPath, d.Decided)
	}
	if d.Decided != "" && d.IsOneWayDoor() {
		return fmt.Errorf("%s.decided: a one-way door waits for the owner; send a question instead", decisionContextPath)
	}
	if d.Decided != "" && d.IfLater != "" {
		return fmt.Errorf("%s.if_later: a record defers nothing; if_later is a question's field", decisionContextPath)
	}
	return nil
}

// ParseTaskRef reads context.task_ref, the task a question or a record is
// about. ok is false when the key is absent. The value is an opaque,
// case-sensitive string of 1 to 64 Unicode code points with no white space,
// no control characters and no bidi format characters: ids such as
// myproj-abcd.2, PROJ-42, #123 and 42 are all legal. Shape
// never proves the task exists; a reader matches the value by exact
// equality against the ids of the tasks it actually has.
func ParseTaskRef(context map[string]any) (string, bool, error) {
	raw, ok := context[TaskRefKey]
	if !ok {
		return "", false, nil
	}
	if raw == nil {
		return "", true, fmt.Errorf("context.%s: want text, got null", TaskRefKey)
	}
	s, isString := raw.(string)
	if !isString {
		return "", true, fmt.Errorf("context.%s: want text, got %s", TaskRefKey, jsonKindName(reflect.TypeOf(raw).Kind()))
	}
	if s == "" {
		return "", true, fmt.Errorf("context.%s: want a non-empty string or an absent key", TaskRefKey)
	}
	if utf8.RuneCountInString(s) > decisionTaskRefMax {
		return "", true, fmt.Errorf("context.%s: longer than %d code points", TaskRefKey, decisionTaskRefMax)
	}
	if strings.ContainsFunc(s, IsControl) || strings.ContainsFunc(s, IsBidiControl) {
		return "", true, fmt.Errorf("context.%s: holds a control or bidi character", TaskRefKey)
	}
	if strings.ContainsFunc(s, unicode.IsSpace) {
		return "", true, fmt.Errorf("context.%s: holds white space", TaskRefKey)
	}
	return s, true, nil
}

// DecisionEnvelope is the part of a message's envelope a decision must
// agree with. Opens is computed by the caller with
// thread.OpensObligation(kind, labels): format never imports thread.
type DecisionEnvelope struct {
	Kind     string
	Opens    bool // the message opens an obligation
	Priority string
	Notify   string
	Timers   bool // a reply-by or a news-by is set
}

// CheckEnvelope states the one agreement between a decision and its
// message's envelope. A record (decided set) needs an explicit two-way
// door, asks for nothing — never blocking, kind decision, low priority,
// passive delivery, no timers — and states each of those exactly: an
// empty priority or notify is a refusal, because on the wire an omitted
// value is wake-eligible or defaults up, and a foreign writer must put
// the record's values in the file. The CLI fills the flags before the
// check runs, so its user may omit them. A one-way door is a question
// the owner answers: the message must open an obligation and always
// block. A two-way question carries no extra rule.
func (d Decision) CheckEnvelope(e DecisionEnvelope) error {
	if d.Decided != "" {
		if d.Door != DoorTwoWay {
			return fmt.Errorf(`%s.door: a record needs door "two-way" stated explicitly; the owner reads it as the promise the decision can be undone`, decisionContextPath)
		}
		if d.Blocking {
			return fmt.Errorf("%s.blocking: a record asks for nothing; drop blocking", decisionContextPath)
		}
		if e.Kind != KindDecision {
			return fmt.Errorf("--kind %s: a message with context.decision.decided is a record; send it as --kind %s", e.Kind, KindDecision)
		}
		if e.Priority != PriorityLow {
			return fmt.Errorf("--priority %s: a decision record is priority %s exactly; set it (an omitted priority is not low)", e.Priority, PriorityLow)
		}
		if e.Notify != NotifyPassive {
			return fmt.Errorf("--notify %s: a decision record is %s delivery exactly; set it (an omitted notify is wake-eligible)", e.Notify, NotifyPassive)
		}
		if e.Timers {
			return fmt.Errorf("--follow-up or --news-within: a decision record starts no turn and arms no timer")
		}
		return nil
	}
	if d.IsOneWayDoor() {
		if !e.Opens {
			return fmt.Errorf("%s.door: a one-way door is a question the owner answers; --kind %s never waits on the owner", decisionContextPath, e.Kind)
		}
		if !d.Blocking {
			return fmt.Errorf("%s.blocking: a one-way door is always blocking; set blocking to true", decisionContextPath)
		}
	}
	return nil
}

// IsDecisionRecord reports whether the context carries a taken option: such
// a message records a decision instead of asking for one.
func IsDecisionRecord(context map[string]any) bool {
	d, ok, _ := ParseDecision(context)
	return ok && d.Decided != ""
}
