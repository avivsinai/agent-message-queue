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
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const looseQuestionMarkerTTL = 24 * time.Hour

var (
	looseQuestionFence     = regexp.MustCompile("(?s)```.*?```")
	looseQuestionParagraph = regexp.MustCompile(`\n\s*\n`)
	looseQuestionSentence  = regexp.MustCompile(`[.!?:][*_\)"'\]]*\s+`)
	looseQuestionListItem  = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s+`)
	looseQuestionAsk       = regexp.MustCompile(`(?i)^(?:(?:should|shall|can|could|may)\s+(?:i|we)\b|do\s+you\s+(?:want|prefer|approve|agree|mind)\b|would\s+you\s+(?:like|prefer|rather)\b|want\s+me\s+to\b|can\s+you\s+confirm\b|(?:is\s+it\s+)?ok(?:ay)?\s+(?:to|if)\b|are\s+you\s+ok(?:ay)?\s+with\b|any\s+objections?\b)`)
	looseQuestionCourtesy  = regexp.MustCompile(`(?i)\b(?:anything\s+else|is\s+there\s+anything\s+else|what\s+else|any\s+(?:other\s+|more\s+)?questions?|let\s+me\s+know\s+if\s+you\s+need\s+anything|hope\s+this\s+helps|does\s+(?:this|that|it)\s+make\s+sense)\b`)
)

type looseQuestionStopState struct {
	Schema   int    `json:"schema"`
	LastStop string `json:"last_stop"`
	Nudged   bool   `json:"nudged,omitempty"`
}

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
	text = looseQuestionFence.ReplaceAllString(strings.TrimSpace(text), "")
	if index := strings.Index(text, "```"); index >= 0 {
		text = text[:index]
	}
	paragraphs := looseQuestionParagraph.Split(text, -1)
	paragraph := strings.TrimSpace(paragraphs[len(paragraphs)-1])
	if paragraph == "" {
		return false
	}
	lines := strings.Split(paragraph, "\n")
	line := looseQuestionListItem.ReplaceAllString(lines[len(lines)-1], "")
	line = strings.Trim(line, " \t\r\n*_`\"'")
	if parts := looseQuestionSentence.Split(line, -1); len(parts) > 1 {
		line = parts[len(parts)-1]
	}
	if looseQuestionCourtesy.MatchString(line) {
		return false
	}
	return looseQuestionAsk.MatchString(line) && strings.HasSuffix(line, "?")
}

func looseQuestionMarkerPath(root, me, session, agent string) string {
	digest := sha256.Sum256([]byte(session + "\x00" + agent))
	name := ".loose-owner-question-" + hex.EncodeToString(digest[:8]) + ".json"
	return filepath.Join(fsq.AgentBase(root, me), name)
}

func pruneLooseQuestionMarkers(root, me string, now time.Time) {
	matches, err := filepath.Glob(filepath.Join(fsq.AgentBase(root, me), ".loose-owner-question-*.json"))
	if err != nil {
		return
	}
	for _, path := range matches {
		info, err := os.Lstat(path)
		if err == nil && now.Sub(info.ModTime()) >= looseQuestionMarkerTTL {
			_ = os.Remove(path)
		}
	}
}

func looseQuestionSentSince(root, me string, since time.Time) bool {
	entries, err := os.ReadDir(fsq.AgentOutboxSent(root, me))
	if err != nil {
		return false
	}
	for index := len(entries) - 1; index >= 0; index-- {
		entry := entries[index]
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		header, err := format.ReadHeaderFile(filepath.Join(fsq.AgentOutboxSent(root, me), entry.Name()))
		if err != nil {
			continue
		}
		created, err := time.Parse(time.RFC3339Nano, header.Created)
		if err != nil {
			continue
		}
		if !created.After(since) {
			break
		}
		if header.Kind != format.KindQuestion {
			continue
		}
		for _, recipient := range header.To {
			if recipient == reservedHumanHandle {
				return true
			}
		}
	}
	return false
}

// looseOwnerQuestionStop returns one block per stop chain. Its separate
// marker is advisory and older AMQ versions never read it.
func looseOwnerQuestionStop(root, me, session, agent, message string, active bool) map[string]string {
	now := time.Now().UTC()
	pruneLooseQuestionMarkers(root, me, now)
	marker := looseQuestionMarkerPath(root, me, session, agent)
	old := looseQuestionStopState{Schema: 1}
	if _, ok := readCoopHookRecord(marker, &old); !ok {
		old = looseQuestionStopState{Schema: 1}
	}
	previousStop, err := time.Parse(time.RFC3339Nano, old.LastStop)
	if err != nil {
		previousStop = now.Add(-looseQuestionMarkerTTL)
	}
	block := !active && looseOwnerQuestionMessage(message) && !old.Nudged && !looseQuestionSentSince(root, me, previousStop)
	next := looseQuestionStopState{Schema: 1, LastStop: now.Format(time.RFC3339Nano), Nudged: block}
	if err := writeCoopHookState(marker, next); err != nil || !block {
		return nil
	}
	return map[string]string{
		"decision": "block",
		"reason":   "Ask through AMQ: send user a question with options, a recommendation, and Default; do not wait for the answer.",
	}
}
