package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

var (
	looseQuestionFence     = regexp.MustCompile("(?s)```.*?```")
	looseQuestionParagraph = regexp.MustCompile(`\n\s*\n`)
	looseQuestionListItem  = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s+`)
	looseQuestionAsk       = regexp.MustCompile(`(?i)^(?:(?:should|shall|can|could|may)\s+(?:i|we)\b|do\s+you\s+(?:want|prefer|approve|agree|mind)\b|would\s+you\s+(?:like|prefer|rather)\b|want\s+me\s+to\b|can\s+you\s+confirm\b|(?:is\s+it\s+)?ok(?:ay)?\s+(?:to|if)\b|are\s+you\s+ok(?:ay)?\s+with\b|any\s+objections?\b)`)
	looseQuestionCourtesy  = regexp.MustCompile(`(?i)^(?:anything\s+else|is\s+there\s+anything\s+else|what\s+else|any\s+(?:other\s+|more\s+)?questions?|let\s+me\s+know\s+if\s+you\s+need\s+anything|hope\s+this\s+helps|does\s+(?:this|that|it)\s+make\s+sense)\b`)
)

func looseOwnerQuestionEnabled(root string) bool {
	file, _, err := fsq.OpenRegularNoFollow(filepath.Join(root, "meta", "config.json"))
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	var config struct {
		Hooks struct {
			LooseOwnerQuestion bool `json:"loose_owner_question"`
		} `json:"hooks"`
	}
	if err := json.NewDecoder(io.LimitReader(file, 1<<20)).Decode(&config); err != nil {
		return false
	}
	return config.Hooks.LooseOwnerQuestion
}

func looseOwnerQuestionMessage(text string) bool {
	text = looseQuestionFence.ReplaceAllString(text, "")
	if index := strings.Index(text, "```"); index >= 0 {
		text = text[:index]
	}
	paragraphs := looseQuestionParagraph.Split(text, -1)
	paragraph := strings.TrimSpace(paragraphs[len(paragraphs)-1])
	if paragraph == "" || looseQuestionFiledInAMQ(paragraph) {
		return false
	}
	paragraph = looseQuestionListItem.ReplaceAllString(paragraph, "")
	paragraph = strings.Trim(paragraph, " \t\r\n*_`\"'")
	if looseQuestionCourtesy.MatchString(paragraph) {
		return false
	}
	return looseQuestionAsk.MatchString(paragraph) && strings.HasSuffix(paragraph, "?")
}

func looseQuestionFiledInAMQ(text string) bool {
	lower := strings.ToLower(text)
	if !strings.Contains(lower, "amq") || !strings.Contains(lower, "question") {
		return false
	}
	for _, verb := range []string{"sent", "filed", "posted", "recorded", "asked"} {
		if strings.Contains(lower, verb) {
			return true
		}
	}
	return false
}

func looseQuestionMarkerPath(root, me, session, agent string) string {
	digest := sha256.Sum256([]byte(session + "\x00" + agent))
	name := ".loose-owner-question-" + hex.EncodeToString(digest[:8]) + ".json"
	return filepath.Join(fsq.AgentBase(root, me), name)
}

func looseQuestionMarkerExists(path string) bool {
	file, _, err := fsq.OpenRegularNoFollow(path)
	if err != nil {
		return false
	}
	_ = file.Close()
	return true
}

// looseOwnerQuestionStop returns one block per stop chain. Its separate
// marker is advisory and older AMQ versions never read it.
func looseOwnerQuestionStop(root, me, session, agent, message string) map[string]string {
	marker := looseQuestionMarkerPath(root, me, session, agent)
	if !looseOwnerQuestionMessage(message) {
		_ = os.Remove(marker)
		return nil
	}
	if looseQuestionMarkerExists(marker) {
		_ = os.Remove(marker)
		return nil
	}
	if err := writeCoopHookState(marker, struct {
		Schema int `json:"schema"`
	}{Schema: 1}); err != nil {
		return nil
	}
	return map[string]string{
		"decision": "block",
		"reason":   "Ask through AMQ: send user a question with options, a recommendation, and Default; do not wait for the answer.",
	}
}
