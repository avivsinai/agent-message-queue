package board

import (
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// ObservedModel is native provider evidence for board display. It is not a
// declaration and never participates in dispatch-land confirmation.
type ObservedModel struct {
	Model  string    `json:"model"`
	Source string    `json:"source"`
	At     time.Time `json:"at"`
}

// ObservedModel returns the latest model on a unique ready native binding.
// A missing/conflicting seat start, ambiguous binding, or same-time model
// conflict stays unknown. This method does not change ModelAt's contract.
func (s Snapshot) ObservedModel(seat usage.RosterKey, at time.Time) (ObservedModel, bool) {
	started, conflicting := seatStartTimes(s.Input.Results)
	if at.IsZero() || seat.Handle == "" || conflicting[seat] {
		return ObservedModel{}, false
	}
	if start, ok := started[seat]; !ok || start.IsZero() || at.Before(start) {
		return ObservedModel{}, false
	}
	type binding struct {
		harness string
		id      string
	}
	owners := map[usage.SessionRef]usage.RosterKey{}
	ambiguous := map[usage.SessionRef]bool{}
	current := map[binding]bool{}
	for _, conversation := range s.nativeConversations() {
		if conversation.State != "ready" || conversation.ID == "" {
			continue
		}
		owner := usage.RosterKey{Session: conversation.Session, Handle: conversation.Handle}
		ref := usage.SessionRef{Harness: conversation.Provider, ID: conversation.ID}
		if previous, ok := owners[ref]; ok && previous != owner {
			ambiguous[ref] = true
		}
		owners[ref] = owner
		if owner == seat {
			current[binding{harness: conversation.Provider, id: conversation.ID}] = true
		}
	}
	if len(current) != 1 {
		return ObservedModel{}, false
	}
	var latest time.Time
	var model string
	conflict := false
	for _, observation := range s.ModelObservations {
		ref := usage.SessionRef{Harness: observation.Harness, ID: observation.ConversationID}
		if !current[binding{harness: observation.Harness, id: observation.ConversationID}] || ambiguous[ref] || owners[ref] != seat {
			continue
		}
		if observation.Session != seat.Session || observation.Handle != seat.Handle {
			continue
		}
		if observation.At.IsZero() || observation.At.After(at) || observation.At.Before(started[seat]) {
			continue
		}
		observed := NormalizeModelID(observation.Model)
		if observation.At.Equal(latest) && observed != model {
			conflict = true
		}
		if observation.At.After(latest) {
			latest, model, conflict = observation.At, observed, false
		}
	}
	if latest.IsZero() || model == "" || conflict {
		return ObservedModel{}, false
	}
	return ObservedModel{Model: model, Source: "native_observation", At: latest.UTC()}, true
}

const modelLabelTextLimit = 80

func cleanModelLabel(value string) string {
	return clean(strings.TrimSpace(value))
}

func modelLabelText(value string) string {
	value = cleanModelLabel(value)
	runes := []rune(value)
	if len(runes) <= modelLabelTextLimit {
		return value
	}
	return string(runes[:modelLabelTextLimit-1]) + "…"
}

// DeclaredModelLabel distinguishes owner intent from the latest native model
// observation. Raw declaration and observation fields remain unchanged.
func DeclaredModelLabel(declared string, observed *ObservedModel) string {
	declared = cleanModelLabel(declared)
	observedModel := ""
	if observed != nil {
		observedModel = cleanModelLabel(observed.Model)
	}
	if declared == "" {
		return modelLabelText(observedModel)
	}
	if observedModel == "" {
		return modelLabelText(declared) + " requested · not yet reported"
	}
	if SameModel(declared, observedModel) {
		return modelLabelText(declared)
	}
	return modelLabelText(declared) + " requested · running " + modelLabelText(observedModel)
}

// plainModelName says a model in plain words for the page. The Claude id
// "claude-sonnet-4-5-20250929" reads "Sonnet 4.5", also with a Vertex
// "@date", a Bedrock "us.anthropic." prefix and "-v1:0" version, or a
// "-latest" suffix. The alias "opus" reads "Opus", and the OpenAI id
// "gpt-5.2-codex" reads "GPT-5.2 Codex". Any other id keeps its own name,
// without a provider prefix.
func plainModelName(id string) string {
	name := cleanModelLabel(id)
	if slash := strings.LastIndex(name, "/"); slash >= 0 {
		name = name[slash+1:]
	}
	normal := NormalizeModelID(name)
	if at := strings.IndexByte(normal, '@'); at > 0 {
		normal = normal[:at]
	}
	if match := bedrockModelID.FindStringSubmatch(normal); match != nil {
		normal = match[1]
	}
	normal = strings.TrimSuffix(normal, "-latest")
	if strings.HasPrefix(normal, "gpt-") {
		return gptModelName(normal, name)
	}
	parts := strings.Split(strings.TrimPrefix(normal, "claude-"), "-")
	if n := len(parts); n > 1 && len(parts[n-1]) == 8 && modelNumber(parts[n-1]) {
		parts = parts[:n-1]
	}
	family, version := "", []string{}
	for _, part := range parts {
		switch {
		case family == "" && (part == "opus" || part == "sonnet" || part == "haiku" || part == "fable"):
			family = part
		case len(part) <= 2 && modelNumber(part):
			version = append(version, part)
		default:
			return modelLabelText(name)
		}
	}
	if family == "" || len(version) > 2 || len(version) > 0 && !strings.HasPrefix(normal, "claude-") {
		return modelLabelText(name)
	}
	return strings.TrimSpace(strings.ToUpper(family[:1]) + family[1:] + " " + strings.Join(version, "."))
}

// modelVariants says in plain words what sets a model id apart from another
// id with the same plain name: its context tag, its cloud and Bedrock
// region, a "latest" alias and its release date, in that order. An id with
// none of these gives none.
func modelVariants(id string) []string {
	name := strings.ToLower(cleanModelLabel(id))
	var out []string
	if open := strings.LastIndex(name, "["); open > 0 && strings.HasSuffix(name, "]") {
		if tag := name[open+1 : len(name)-1]; tag == "1m" {
			out = append(out, "1M context")
		} else if tag != "" {
			out = append(out, tag)
		}
		name = name[:open]
	}
	if slash := strings.LastIndex(name, "/"); slash >= 0 {
		name = name[slash+1:]
	}
	switch match := bedrockModelID.FindStringSubmatch(name); {
	case match != nil:
		out = append(out, "Bedrock")
		if region, _, ok := strings.Cut(name, ".anthropic."); ok {
			out = append(out, strings.ToUpper(region))
		}
		name = match[1]
	case strings.Contains(name, "@"):
		out = append(out, "Vertex")
		name = strings.ReplaceAll(name, "@", "-")
	case strings.HasSuffix(name, "-latest"):
		out = append(out, "latest")
	}
	parts := strings.Split(name, "-")
	if last := parts[len(parts)-1]; len(last) == 8 && modelNumber(last) {
		out = append(out, last[:4]+"-"+last[4:6]+"-"+last[6:])
	}
	return out
}

// bedrockModelID is a Bedrock model id: an optional region, "anthropic.",
// the Claude id, and an optional "-v1:0" version.
var bedrockModelID = regexp.MustCompile(`^(?:[a-z]+\.)?anthropic\.(claude-.+?)(?:-v\d+(?::\d+)?)?$`)

// gptModelName says an OpenAI id in plain words: "gpt-5.2-codex" reads
// "GPT-5.2 Codex". An id of another shape keeps its name.
func gptModelName(normal, name string) string {
	parts := strings.Split(normal, "-")
	if len(parts) < 2 || !gptVersion.MatchString(parts[1]) {
		return modelLabelText(name)
	}
	words := []string{"GPT-" + parts[1]}
	for _, part := range parts[2:] {
		if part == "" || strings.Trim(part, "abcdefghijklmnopqrstuvwxyz") != "" {
			return modelLabelText(name)
		}
		words = append(words, strings.ToUpper(part[:1])+part[1:])
	}
	return strings.Join(words, " ")
}

var gptVersion = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?[a-z]?$`)

func modelNumber(part string) bool {
	return part != "" && strings.Trim(part, "0123456789") == ""
}

// pageModelText is a seat's model on the page, in plain words. It names the
// model the seat reports. It names the requested model only when no report
// confirms it: "Opus requested · not yet reported" before any report, and
// "Opus requested · runs Sonnet 4.5" when the report names another model.
func pageModelText(declared string, reported []string) string {
	var same, other []string
	for _, id := range reported {
		name := plainModelName(id)
		if declared != "" && (SameModel(declared, id) || plainModelName(declared) == name) {
			if !slices.Contains(same, name) {
				same = append(same, name)
			}
		} else if !slices.Contains(other, name) {
			other = append(other, name)
		}
	}
	switch {
	case declared == "":
		return strings.Join(other, ", ")
	case len(same) > 0:
		return strings.Join(same, ", ")
	case len(other) > 0:
		return plainModelName(declared) + modelRequestedRuns + strings.Join(other, ", ")
	}
	return plainModelName(declared) + modelRequestedNotReported
}

const (
	modelRequestedRuns        = " requested · runs "
	modelRequestedNotReported = " requested · not yet reported"
)

// pageCardModel shortens pageModelText for a chart card: the model the seat
// runs, else the one its team requested. The details panel and the List keep
// the full words.
func pageCardModel(text string) string {
	if _, runs, ok := strings.Cut(text, modelRequestedRuns); ok {
		return runs
	}
	return strings.TrimSuffix(text, modelRequestedNotReported)
}

func observedModelText(observed *ObservedModel) string {
	if observed == nil || observed.Model == "" {
		return ""
	}
	return "observed " + modelLabelText(observed.Model) + " · " + observed.Source + " · " + observed.At.Local().Format("2006-01-02 15:04:05 MST")
}
