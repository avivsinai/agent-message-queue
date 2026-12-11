package source

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// ReadHistory uses AMQ's metadata enumeration and existing full-body export.
// A missing export is a coverage gap, including commands that warned but
// returned success. Nothing here consumes mail or infers task identity.
// Message ids that pruned reports are pruned history and are not exported;
// a nil pruned exports all history. A message in held is already
// published with its immutable content: it is carried with the currently
// enumerated copies and not exported again, so each pass spends its bounds on
// messages the snapshot lacks and every thread is reached in finite passes.
func ReadHistory(ctx context.Context, env board.Env, base string, pruned func(id string) bool, held map[string]board.Message) (board.Result, []board.Message, [][]byte, map[string]board.AnswerReceipt) {
	ctx, cancel := context.WithTimeout(ctx, board.SourceTimeout)
	defer cancel()
	result := board.Result{Status: board.StatusOK, ObservedAt: env.Now(), Feeds: []board.Column{board.ColumnRequests}}
	gap := func(detail string) {
		result.Status = board.StatusDegraded
		result.Coverage.Unresolved++
		if result.Coverage.Detail != "" {
			result.Coverage.Detail += "; "
		}
		result.Coverage.Detail += detail
	}
	raw, err := listHistory(ctx, env, base, held)
	if err != nil {
		result.ReadFailed = true
		log.Printf("amq-board: %s", board.PublicCommandDetail("history enumeration failed", err))
		gap(fmt.Sprintf("history enumeration failed (exit %d)", exitcode.GetExitCode(err)))
		return result, nil, nil, nil
	}
	var index struct {
		Schema   string `json:"schema"`
		BaseRoot string `json:"base_root"`
		Threads  []struct {
			ID         string   `json:"thread_id"`
			MessageIDs []string `json:"message_ids"`
			Roots      []struct {
				Root       string   `json:"root"`
				Session    string   `json:"session"`
				Agents     []string `json:"agents"`
				MessageIDs []string `json:"message_ids"`
			} `json:"roots"`
		} `json:"threads"`
		Coverage struct {
			Complete bool              `json:"complete"`
			Skipped  []json.RawMessage `json:"skipped"`
		} `json:"coverage"`
	}
	if err = json.Unmarshal(raw, &index); err != nil || index.Schema != "amq/thread-list/v1" || filepath.Clean(index.BaseRoot) != base {
		result.ReadFailed = true
		gap("history enumeration schema or root not accepted")
		return result, nil, nil, nil
	}
	if !index.Coverage.Complete {
		gap(fmt.Sprintf("history enumeration skipped %d records", len(index.Coverage.Skipped)))
	}
	if pruned != nil {
		threads := index.Threads[:0]
		for _, record := range index.Threads {
			roots := record.Roots[:0]
			for _, root := range record.Roots {
				ids := root.MessageIDs[:0]
				for _, id := range root.MessageIDs {
					if !pruned(id) {
						ids = append(ids, id)
					}
				}
				if root.MessageIDs = ids; len(ids) > 0 {
					roots = append(roots, root)
				}
			}
			if record.Roots = roots; len(roots) > 0 {
				threads = append(threads, record)
			}
		}
		index.Threads = threads
	}
	totalOccurrences := 0
	for _, record := range index.Threads {
		for _, root := range record.Roots {
			totalOccurrences += len(root.MessageIDs)
		}
	}
	// Pre-size copyFacts and back single-copy slices from one pool so every
	// pass avoids per-message slice and root.Agents allocations.
	copyFacts := make(map[string][]board.MessageCopy, totalOccurrences)
	copyPool := make([]board.MessageCopy, 0, totalOccurrences)
	for _, record := range index.Threads {
		for _, root := range record.Roots {
			agents := slices.Clip(append([]string(nil), root.Agents...))
			for _, id := range root.MessageIDs {
				if existing, ok := copyFacts[id]; !ok {
					n := len(copyPool)
					copyPool = append(copyPool, board.MessageCopy{Root: root.Root, Session: root.Session, Agents: agents})
					copyFacts[id] = copyPool[n : n+1 : n+1]
				} else {
					copyFacts[id] = append(existing, board.MessageCopy{Root: root.Root, Session: root.Session, Agents: agents})
				}
			}
		}
	}
	// Carry already-verified held messages directly into the output slice and
	// remove them from copyFacts so only unheld IDs remain to be exported.
	messages := make([]board.Message, 0, len(copyFacts))
	for key, message := range held {
		if len(key) <= len(base)+1 || key[len(base)] != '#' || !strings.HasPrefix(key, base) {
			continue
		}
		id := key[len(base)+1:]
		copies, ok := copyFacts[id]
		if !ok {
			continue
		}
		message.Copies = copies
		messages = append(messages, message)
		delete(copyFacts, id)
	}
	var blobs [][]byte
	if len(copyFacts) > 0 {
		contentByID := make(map[string]string, len(copyFacts))
		exportedByID := make(map[string]board.Message, len(copyFacts))
		needsExport := func(record int) bool {
			for _, root := range index.Threads[record].Roots {
				for _, id := range root.MessageIDs {
					if _, unheld := copyFacts[id]; unheld {
						return true
					}
				}
			}
			return false
		}
		used := len(raw)
		exporting := 0
	acquire:
		for n, record := range index.Threads {
			if !needsExport(n) {
				continue
			}
			if exporting >= 1000 || used >= 64<<20 {
				for m := n; m < len(index.Threads); m++ {
					if needsExport(m) {
						result.Coverage.Truncated++
					}
				}
				gap("history acquisition bound reached")
				break
			}
			exporting++
			for _, root := range record.Roots {
				expected := map[string]bool{}
				var unheld []string
				for _, id := range root.MessageIDs {
					if _, need := copyFacts[id]; need {
						expected[id] = true
						unheld = append(unheld, id)
					}
				}
				if len(root.MessageIDs) > 0 && len(unheld) == 0 {
					continue
				}
				root.MessageIDs = unheld
				seen := map[string]bool{}
				if len(expected) == 0 {
					gap("history root has no enumerated message identities")
					continue
				}
				rel, err := filepath.Rel(base, root.Root)
				if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
					gap("history root outside canonical base")
					continue
				}
				if len(root.Agents) == 0 {
					gap("history root has no agents")
					continue
				}
				batches, err := historyBatches(root.MessageIDs)
				if err != nil {
					gap(err.Error())
					continue
				}
				for _, batch := range batches {
					if ctx.Err() != nil {
						gap("history acquisition deadline reached")
						break acquire
					}
					body, err := env.Run.RunLimited(ctx, env.Dir, []string{"amq", "thread", "--id", record.ID, "--agents", strings.Join(root.Agents, ","), "--message-ids", strings.Join(batch, ","), "--include-body", "--json", "--root", root.Root}, 8<<20)
					if err != nil {
						log.Printf("amq-board: %s", board.PublicCommandDetail(fmt.Sprintf("history export failed for thread %s session %s", record.ID, root.Session), err))
						gap(fmt.Sprintf("history export failed (exit %d)", exitcode.GetExitCode(err)))
						continue
					}
					var entries []thread.Entry
					if err = json.Unmarshal(body, &entries); err != nil {
						gap("history export unreadable")
						continue
					}
					if used+len(body) > 64<<20 {
						gap("history body bound reached")
						break acquire
					}
					used += len(body)
					for _, entry := range entries {
						if entry.ID == "" || entry.Thread != record.ID || !expected[entry.ID] {
							gap("history message identity not accepted")
							continue
						}
						content, _ := json.Marshal(entry)
						fingerprint := sha256.Sum256(content)
						contentHash := hex.EncodeToString(fingerprint[:])
						if previous, ok := contentByID[entry.ID]; ok && previous != contentHash {
							gap("conflicting content for message ID: " + entry.ID)
							continue
						}
						contentByID[entry.ID] = contentHash
						blobs = append(blobs, content)
						seen[entry.ID] = true
						message, exists := exportedByID[entry.ID]
						if !exists {
							message = board.MessageFromEntry(base, root.Root, root.Session, entry, contentHash)
							message.Copies = nil
						}
						message.Copies = copyFacts[entry.ID]
						exportedByID[entry.ID] = message
					}
				}
				for _, id := range root.MessageIDs {
					if !seen[id] {
						scope := "base session"
						if root.Session != "" {
							scope = "session " + root.Session
						}
						gap("enumerated message body missing in " + scope + ": " + id)
					}
				}
			}
		}
		for _, message := range exportedByID {
			messages = append(messages, message)
		}
	}
	sort.Slice(messages, func(i, j int) bool { return messages[i].Key < messages[j].Key })
	return result, messages, blobs, readAnswerReceipts(ctx, env, messages)
}

// listHistory streams only verified listing fields for this base so the
// watcher does not materialize a multi-MB JSONL buffer on every pass. The
// scan still discovers occurrences and reads the headers of newly arrived mail.
func listHistory(ctx context.Context, env board.Env, base string, held map[string]board.Message) ([]byte, error) {
	args := []string{"amq", "thread", "list", "--all-sessions", "--json"}
	runner := env.Run
	if input, ok := runner.(board.InputRunner); ok && len(held) > 0 {
		if reader := newKnownEntriesReader(base, held); reader != nil {
			hinted := append(args, "--known-entries", "-")
			out, err := input.WithInput(reader).RunLimited(ctx, env.Dir, hinted, 64<<20)
			// An older companion can still enumerate the same history.
			if exitcode.GetExitCode(err) != exitcode.ExitUsage || !strings.HasSuffix(err.Error(), "flag provided but not defined: -known-entries") {
				return out, err
			}
			fmt.Fprintln(os.Stderr, "amq-board: amq lacks --known-entries; scanning history headers")
		}
	}
	return runner.RunLimited(ctx, env.Dir, args, 64<<20)
}

type knownEntriesReader struct {
	held map[string]board.Message
	keys []string
	idx  int
	buf  []byte
	pos  int
}

func hasBaseKey(key, base, id string) bool {
	return len(key) == len(base)+1+len(id) && key[len(base)] == '#' && strings.HasPrefix(key, base) && strings.HasSuffix(key, id)
}

func newKnownEntriesReader(base string, held map[string]board.Message) *knownEntriesReader {
	keys := make([]string, 0, len(held))
	for key, msg := range held {
		if !hasBaseKey(key, base, msg.ID) {
			continue
		}
		if !(thread.KnownEntry{ID: msg.ID, Thread: msg.Thread, Created: msg.Created}).Valid() {
			continue
		}
		keys = append(keys, key)
	}
	if len(keys) == 0 {
		return nil
	}
	return &knownEntriesReader{
		held: held,
		keys: keys,
		buf:  make([]byte, 0, 4096),
	}
}

func (r *knownEntriesReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.pos >= len(r.buf) {
		if r.idx >= len(r.keys) {
			return 0, io.EOF
		}
		r.buf = r.buf[:0]
		r.pos = 0
		for r.idx < len(r.keys) && len(r.buf) < 4096 {
			msg := r.held[r.keys[r.idx]]
			r.idx++
			r.buf = appendKnownEntryLine(r.buf, msg.ID, msg.Thread, msg.Created)
		}
	}
	n := copy(p, r.buf[r.pos:])
	r.pos += n
	return n, nil
}

func appendKnownEntryLine(dst []byte, id, threadID, created string) []byte {
	dst = append(dst, `{"id":`...)
	dst = appendJSONString(dst, id)
	dst = append(dst, `,"thread":`...)
	dst = appendJSONString(dst, threadID)
	dst = append(dst, `,"created":`...)
	dst = appendJSONString(dst, created)
	dst = append(dst, "}\n"...)
	return dst
}

func appendJSONString(dst []byte, s string) []byte {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b < 0x20 || b >= 0x80 || b == '\\' || b == '"' || b == '<' || b == '>' || b == '&' {
			encoded, _ := json.Marshal(s)
			return append(dst, encoded...)
		}
	}
	dst = append(dst, '"')
	dst = append(dst, s...)
	return append(dst, '"')
}

// readAnswerReceipts looks up only the receipts that can change a recent
// answered row. Each lookup uses the answer's exact message id and the
// mailbox that received it; failure or another root means delivered only.
func readAnswerReceipts(ctx context.Context, env board.Env, messages []board.Message) map[string]board.AnswerReceipt {
	cutoff := env.Now().Add(-12 * time.Hour)
	out := map[string]board.AnswerReceipt{}
	// First locate recent user answers without copying the full corpus into a
	// map; most passes have zero candidate answers.
	var candidates []int
	var neededQuestions map[string]bool
	for i := range messages {
		message := &messages[i]
		if message.Kind != "answer" || message.From != "user" || len(message.To) != 1 || len(message.Copies) == 0 || len(message.Refs) == 0 {
			continue
		}
		created, err := time.Parse(time.RFC3339Nano, message.Created)
		if err != nil || created.Before(cutoff) {
			continue
		}
		candidates = append(candidates, i)
		if neededQuestions == nil {
			neededQuestions = map[string]bool{}
		}
		neededQuestions[message.Refs[len(message.Refs)-1]] = false
	}
	if len(candidates) == 0 {
		return out
	}
	for i := range messages {
		message := &messages[i]
		if _, wanted := neededQuestions[message.ID]; wanted && message.Kind == "question" && slices.Contains(message.To, "user") {
			neededQuestions[message.ID] = true
		}
	}
	for _, idx := range candidates {
		message := messages[idx]
		if !neededQuestions[message.Refs[len(message.Refs)-1]] {
			continue
		}
		answerKey := message.Key
		messageID := message.ID
		found := false
		for _, copy := range message.Copies {
			if !slices.Contains(copy.Agents, message.To[0]) {
				continue
			}
			raw, err := env.Run.Run(ctx, env.Dir, []string{"amq", "receipts", "list", "--root", copy.Root, "--me", message.To[0], "--msg-id", messageID, "--stage", "drained", "--json"})
			if err != nil {
				continue
			}
			var result struct {
				Receipts []struct {
					MsgID     string `json:"msg_id"`
					Sender    string `json:"sender"`
					Consumer  string `json:"consumer"`
					Stage     string `json:"stage"`
					EmittedAt string `json:"emitted_at"`
					Owed      bool   `json:"owed"`
				}
			}
			if err := json.Unmarshal(raw, &result); err != nil {
				continue
			}
			for _, r := range result.Receipts {
				readAt, err := time.Parse(time.RFC3339Nano, r.EmittedAt)
				if r.Owed || r.MsgID != messageID || r.Sender != message.From || r.Consumer != message.To[0] || r.Stage != "drained" || err != nil {
					continue
				}
				out[answerKey] = board.AnswerReceipt{Asker: r.Consumer, ReadAt: readAt}
				found = true
				break
			}
			if found {
				break
			}
		}
	}
	return out
}

// Bound both argument count and UTF-8 bytes below platform command-line limits.
func historyBatches(ids []string) ([][]string, error) {
	var batches [][]string
	var batch []string
	size := 0
	for _, id := range ids {
		n := len(id) + 1
		if n > 8<<10 {
			return nil, fmt.Errorf("history message identity exceeds argument bound")
		}
		if len(batch) >= 128 || size+n > 8<<10 {
			batches = append(batches, batch)
			batch, size = nil, 0
		}
		batch = append(batch, id)
		size += n
	}
	if len(batch) > 0 {
		batches = append(batches, batch)
	}
	return batches, nil
}
