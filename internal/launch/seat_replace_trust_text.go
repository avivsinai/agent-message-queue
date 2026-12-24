package launch

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// ValidTrustDigest reports the exact form in which a refusal prints a trust digest.
func ValidTrustDigest(digest string) bool {
	return validDigest(digest) && digest == strings.ToLower(digest)
}

// SeatReplaceTrustText is what the owner reads before trusting a changed
// declaration. The terminal question and the JSON refusal both use it, so the
// two surfaces cannot describe the same digest differently. The plan holds only
// digests of the seat instructions, and it omits a resume prompt from a fresh
// plan, so the text prints every instruction in full.
func SeatReplaceTrustText(req SeatReplaceRequest, plan Plan, digest string) (string, error) {
	authority, err := PlanAuthorityLines(plan)
	if err != nil {
		return "", err
	}
	amqPath, err := resolveLaunchAMQExecutable(req.AMQPath, req.ProjectRoot)
	if err != nil {
		return "", err
	}
	// The digest covers each seat's declared resume policy, not the policy of
	// this one run, so the printed plan shows the declared value.
	plan.Agents = slices.Clone(plan.Agents)
	for i := range plan.Agents {
		if declared, found := findDeclaredAgent(req.Config, plan.Agents[i].Handle); found {
			plan.Agents[i].ResumePolicy = declared.ResumePolicy
		}
	}
	var planJSON bytes.Buffer
	encoder := json.NewEncoder(&planJSON)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(plan); err != nil {
		return "", err
	}

	var text strings.Builder
	section := func(title string, lines []string) {
		if len(lines) == 0 {
			return
		}
		text.WriteString(title + ":\n")
		for _, line := range lines {
			text.WriteString("  " + line + "\n")
		}
	}
	section("Authority", authority)
	section("Instructions", trustInstructionLines(req.Config))
	section("Also trusted", trustDeclarationLines(req.Config, amqPath))
	fmt.Fprintf(&text, "Launch plan (%s):\n%s", digest, planJSON.String())
	return visibleTrustText(text.String()), nil
}

func trustInstructionLines(cfg ProjectConfig) []string {
	var lines []string
	for _, agent := range cfg.Agents {
		for _, input := range []struct {
			name  string
			value *InitialInputRequest
		}{{"initial_input", agent.InitialInput}, {"resume_input", agent.ResumeInput}} {
			if input.value == nil {
				continue
			}
			lines = append(lines, fmt.Sprintf("%s: %s (%s)", agent.Handle, input.name, input.value.Kind))
			// Every line of the prompt carries a marker, so a prompt cannot
			// print a line that reads as another part of this text.
			// A typed backslash is doubled, so it cannot read as an escape.
			for _, line := range strings.Split(strings.ReplaceAll(input.value.Value, `\`, `\\`), "\n") {
				lines = append(lines, "  | "+line)
			}
		}
	}
	return lines
}

// trustDeclarationLines names what the digest covers and the plan does not show.
func trustDeclarationLines(cfg ProjectConfig, amqPath string) []string {
	lines := []string{fmt.Sprintf("AMQ program: %q", amqPath), fmt.Sprintf("schema: %d", cfg.Schema)}
	layout := cfg.Layout.Type
	if cfg.Layout.Target != "" {
		layout += fmt.Sprintf(", target %q", cfg.Layout.Target)
	}
	lines = append(lines, "layout: "+layout,
		fmt.Sprintf("default_session: %q", cfg.DefaultSession),
		"named: "+declaredNamed(cfg.Named))
	for _, consultant := range cfg.Consultants {
		lines = append(lines, fmt.Sprintf("consultant %d: program %q, model %q, effort %q", consultant.N, consultant.Program, consultant.Model, consultant.Effort))
	}
	for _, agent := range cfg.Agents {
		line := fmt.Sprintf("%s: resume_policy %q, named %s, adapter %q", agent.Handle, agent.ResumePolicy, declaredNamed(agent.Named), agent.Adapter)
		if agent.Role != "" {
			line += fmt.Sprintf(", role %q", agent.Role)
		}
		lines = append(lines, line)
		if agent.AdoptConversation != "" {
			lines = append(lines, fmt.Sprintf("%s: adopts saved conversation %q", agent.Handle, agent.AdoptConversation))
		}
	}
	return lines
}

func declaredNamed(named *bool) string {
	if named == nil {
		return "not set"
	}
	return strconv.FormatBool(*named)
}

// blankTrustRunes are printable characters that have no visible glyph and that
// Unicode does not mark as ignorable.
const blankTrustRunes = "\u2800\ufffc\U00013441\U00013442\U00016fe4\U0001d159"

// hiddenTrustRune reports a character that a terminal or page would hide, or
// use to reorder the line. IsPrint alone accepts variation selectors, fillers
// and blank symbols, which can carry text that the reader does not see.
func hiddenTrustRune(r rune) bool {
	return !unicode.IsPrint(r) ||
		unicode.In(r, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point) ||
		strings.ContainsRune(blankTrustRunes, r)
}

// visibleTrustText writes hidden characters as their code point.
func visibleTrustText(text string) string {
	var visible strings.Builder
	for _, r := range text {
		switch {
		case r == '\n' || r == '\t' || !hiddenTrustRune(r):
			visible.WriteRune(r)
		case r > 0xffff:
			fmt.Fprintf(&visible, `\U%08x`, r)
		default:
			fmt.Fprintf(&visible, `\u%04x`, r)
		}
	}
	return visible.String()
}
