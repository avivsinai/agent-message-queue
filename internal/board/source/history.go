package source

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"iter"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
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
			ID    string            `json:"thread_id"`
			Roots []watchThreadRoot `json:"roots"`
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
	invalidNames := 0
	for i := range index.Threads {
		for j := range index.Threads[i].Roots {
			root := &index.Threads[i].Roots[j]
			if root.Agents == nil {
				continue
			}
			var skipped int
			root.Agents, skipped = validMailboxNames(root.Agents)
			invalidNames += skipped
		}
	}
	for i := range index.Threads {
		record := &index.Threads[i]
		roots := record.Roots[:0]
		for _, root := range record.Roots {
			if root.Agents == nil || len(root.Agents) > 0 {
				roots = append(roots, root)
			}
		}
		record.Roots = roots
	}
	recordInvalidMailboxGap(&result.Coverage, invalidNames)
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
		exporter := newHistoryBatchExporter(base, len(raw), len(copyFacts), gap)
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
		exporting := 0
	acquire:
		for n, record := range index.Threads {
			if !needsExport(n) {
				continue
			}
			if exporting >= 1000 || exporter.used >= 64<<20 {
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
				var unheld []string
				for _, id := range root.MessageIDs {
					if _, need := copyFacts[id]; need {
						unheld = append(unheld, id)
					}
				}
				if len(root.MessageIDs) > 0 && len(unheld) == 0 {
					continue
				}
				root.MessageIDs = unheld
				if exporter.exportRoot(ctx, env, record.ID, root, copyFacts) {
					break acquire
				}
			}
		}
		blobs = exporter.blobs
		for _, message := range exporter.exportedByID {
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
		if !isRecentAnswerCandidate(message, cutoff) {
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
		if receipt, ok := lookupDrainedAnswerReceipt(ctx, env, message); ok {
			out[message.Key] = receipt
		}
	}
	return out
}

func isRecentAnswerCandidate(message *board.Message, cutoff time.Time) bool {
	if message.Kind != "answer" || message.From != "user" || len(message.To) != 1 || len(message.Copies) == 0 || len(message.Refs) == 0 {
		return false
	}
	created, err := time.Parse(time.RFC3339Nano, message.Created)
	return err == nil && !created.Before(cutoff)
}

func lookupDrainedAnswerReceipt(ctx context.Context, env board.Env, message board.Message) (board.AnswerReceipt, bool) {
	messageID := message.ID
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
			return board.AnswerReceipt{Asker: r.Consumer, ReadAt: readAt}, true
		}
	}
	return board.AnswerReceipt{}, false
}

// historyBatchExporter owns the shared per-root batch export, size-bound,
// thread/ID, and SHA-256 content-conflict rules for one-shot and watch reads.
type historyBatchExporter struct {
	watch        bool
	base         string
	used         int
	contentByID  map[string]string
	exportedByID map[string]board.Message
	blobs        [][]byte
	gap          func(string)
}

func newHistoryBatchExporter(base string, used, sizeHint int, gap func(string)) *historyBatchExporter {
	return &historyBatchExporter{
		base:         base,
		used:         used,
		contentByID:  make(map[string]string, sizeHint),
		exportedByID: make(map[string]board.Message, sizeHint),
		gap:          gap,
	}
}

// exportRoot exports and validates every requested message ID for one thread
// root. It returns true when the caller must stop the acquisition loop due to
// context cancellation or the cumulative 64 MiB body bound.
func (e *historyBatchExporter) exportRoot(
	ctx context.Context,
	env board.Env,
	threadID string,
	root watchThreadRoot,
	copiesForID map[string][]board.MessageCopy,
) bool {
	expected := make(map[string]bool, len(root.MessageIDs))
	for _, id := range root.MessageIDs {
		expected[id] = true
	}
	seen := map[string]bool{}
	if len(expected) == 0 {
		e.gap("history root has no enumerated message identities")
		return false
	}
	rel, err := filepath.Rel(e.base, root.Root)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		e.gap("history root outside canonical base")
		return false
	}
	if len(root.Agents) == 0 {
		e.gap("history root has no agents")
		return false
	}
	batches, err := historyBatches(root.MessageIDs)
	if err != nil {
		e.gap(err.Error())
		return false
	}
	for _, batch := range batches {
		if ctx.Err() != nil {
			e.gap("history acquisition deadline reached")
			return true
		}
		body, err := env.Run.RunLimited(ctx, env.Dir, []string{"amq", "thread", "--id", threadID, "--agents", strings.Join(root.Agents, ","), "--message-ids", strings.Join(batch, ","), "--include-body", "--json", "--root", root.Root}, 8<<20)
		if err != nil {
			log.Printf("amq-board: history export failed for thread %s session %s: %q", threadID, root.Session, err.Error())
			e.gap(fmt.Sprintf("history export failed (exit %d)", exitcode.GetExitCode(err)))
			continue
		}
		var entries []thread.Entry
		if err = json.Unmarshal(body, &entries); err != nil {
			e.gap("history export unreadable")
			continue
		}
		if e.used+len(body) > 64<<20 {
			e.gap("history body bound reached")
			return true
		}
		e.used += len(body)
		for _, entry := range entries {
			if entry.ID == "" || entry.Thread != threadID || !expected[entry.ID] {
				e.gap("history message identity not accepted")
				continue
			}
			content, _ := json.Marshal(entry)
			fingerprint := sha256.Sum256(content)
			contentHash := hex.EncodeToString(fingerprint[:])
			if previous, ok := e.contentByID[entry.ID]; ok && previous != contentHash {
				e.gap("conflicting content for message ID: " + entry.ID)
				continue
			}
			e.contentByID[entry.ID] = contentHash
			e.blobs = append(e.blobs, content)
			seen[entry.ID] = true
			message, exists := e.exportedByID[entry.ID]
			if !exists {
				message = board.MessageFromEntry(e.base, root.Root, root.Session, entry, contentHash)
				message.Copies = nil
				if e.watch {
					message.ReleaseBody()
				}
			}
			message.Copies = copiesForID[entry.ID]
			e.exportedByID[entry.ID] = message
		}
	}
	for _, id := range root.MessageIDs {
		if !seen[id] {
			scope := "base session"
			if root.Session != "" {
				scope = "session " + root.Session
			}
			e.gap("enumerated message body missing in " + scope + ": " + id)
		}
	}
	return false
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

const (
	watchHistoryMtimeGuard        = 2 * time.Second
	watchHistoryReconcileInterval = 10 * time.Minute
)

type dirStat struct {
	missing bool
	mtime   time.Time
	size    int64
	id      string
}

// WatchHistory tracks mailbox directory stats across watch passes so quiet
// passes skip `amq thread list` and dirty passes stream thread listings into
// deltas without materializing a full []board.Message slice. It never retains
// a HistoryReader or Snapshot across passes.
type WatchHistory struct {
	lastBase     string
	lastGen      uint64
	lastScan     time.Time
	lastMaxMtime time.Time
	lastDirs     map[string]dirStat
	lastResult   board.Result
	lastFailed   bool
	hasGate      bool
}

type watchThreadRoot struct {
	Root       string   `json:"root"`
	Session    string   `json:"session"`
	Agents     []string `json:"agents"`
	MessageIDs []string `json:"message_ids"`
}

func validMailboxNames(agents []string) ([]string, int) {
	valid := agents[:0]
	skipped := 0
	for _, agent := range agents {
		if fsq.ValidateHandle(agent) != nil {
			skipped++
			continue
		}
		valid = append(valid, agent)
	}
	return slices.Clip(valid), skipped
}

type watchThreadRecord struct {
	ID    string            `json:"thread_id"`
	Roots []watchThreadRoot `json:"roots"`
}

type watchExportThread struct {
	id           string
	roots        []watchThreadRoot
	unheldCopies map[string][]board.MessageCopy
}

type watchCopyUpdate struct {
	key    string
	copies []board.MessageCopy
}

// Read enumerates AMQ history incrementally against history (which is used
// only for this pass and never retained). It returns only newly exported or
// copy-changed rows in delta, plus an ObservedHistory that streams the full
// observed set for DigestFacts without allocating a corpus-sized message slice.
func (w *WatchHistory) Read(
	ctx context.Context,
	env board.Env,
	base string,
	pruned func(id string) bool,
	gen uint64,
	history board.HistoryReader,
) (board.Result, []board.Message, [][]byte, map[string]board.AnswerReceipt, *board.ObservedHistory) {
	ctx, cancel := context.WithTimeout(ctx, board.SourceTimeout)
	defer cancel()
	now := env.Now()
	result := board.Result{Status: board.StatusOK, ObservedAt: now, Feeds: []board.Column{board.ColumnRequests}}
	gap := func(detail string) {
		result.Status = board.StatusDegraded
		result.Coverage.Unresolved++
		if result.Coverage.Detail != "" {
			result.Coverage.Detail += "; "
		}
		result.Coverage.Detail += detail
	}

	preDirs, preMaxMtime, preOK := statWatchDirs(base)
	if w.canSkipScan(base, gen, history, now, preDirs, preOK) {
		cached := w.lastResult
		cached.ObservedAt = now
		receipts, err := readAnswerReceiptsFromHistory(ctx, env, history, nil, nil)
		if err != nil {
			w.lastFailed = true
			w.hasGate = false
			result.ReadFailed = true
			gap("history answer receipt envelope unreadable")
			return result, nil, nil, nil, nil
		}
		return cached, nil, nil, receipts, &board.ObservedHistory{Base: history}
	}

	var (
		schema   string
		baseRoot string
		coverage struct {
			Complete bool              `json:"complete"`
			Skipped  []json.RawMessage `json:"skipped"`
		}
		invalidNames   int
		pendingExports []watchExportThread
		copyUpdates    []watchCopyUpdate
		seenHeldCount  int
		seenHeldXOR1   uint64
		seenHeldXOR2   uint64
		seenHeldSum    uint64
		seenHashes     [][2]uint64
		threadCopies   = map[string][]board.MessageCopy{}
		keyHasher      = sha256.New()
		keyBuf         = make([]byte, 0, 256)
	)

	onThread := func(rec watchThreadRecord) {
		for i := range rec.Roots {
			if rec.Roots[i].Agents == nil {
				continue
			}
			var skipped int
			rec.Roots[i].Agents, skipped = validMailboxNames(rec.Roots[i].Agents)
			invalidNames += skipped
		}
		roots := rec.Roots[:0]
		for _, root := range rec.Roots {
			if root.Agents == nil || len(root.Agents) > 0 {
				roots = append(roots, root)
			}
		}
		rec.Roots = roots
		if pruned != nil {
			roots := rec.Roots[:0]
			for _, root := range rec.Roots {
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
			if rec.Roots = roots; len(roots) == 0 {
				return
			}
		}
		clear(threadCopies)
		for _, root := range rec.Roots {
			agents := slices.Clip(root.Agents)
			for _, id := range root.MessageIDs {
				threadCopies[id] = append(threadCopies[id], board.MessageCopy{
					Root:    root.Root,
					Session: root.Session,
					Agents:  agents,
				})
			}
		}
		var unheldCopies map[string][]board.MessageCopy
		for id, copies := range threadCopies {
			if history != nil {
				key := base + "#" + id
				if heldMsg, ok := history.HistoryMeta(key); ok {
					h1, h2 := hashKey128(keyHasher, &keyBuf, heldMsg.Key)
					seenHeldCount++
					seenHeldXOR1 ^= h1
					seenHeldXOR2 ^= h2
					seenHeldSum += mixKey64(h1)
					seenHashes = append(seenHashes, [2]uint64{h1, h2})
					if !sameMessageCopies(heldMsg.Copies, copies) {
						copyUpdates = append(copyUpdates, watchCopyUpdate{
							key:    heldMsg.Key,
							copies: cloneMessageCopies(copies),
						})
					}
					continue
				}
			}
			if unheldCopies == nil {
				unheldCopies = map[string][]board.MessageCopy{}
			}
			unheldCopies[id] = cloneMessageCopies(copies)
		}
		if len(unheldCopies) == 0 {
			return
		}
		exportRoots := make([]watchThreadRoot, 0, len(rec.Roots))
		for _, root := range rec.Roots {
			var unheld []string
			for _, id := range root.MessageIDs {
				if _, need := unheldCopies[id]; need {
					unheld = append(unheld, id)
				}
			}
			if len(root.MessageIDs) > 0 && len(unheld) == 0 {
				continue
			}
			root.MessageIDs = unheld
			exportRoots = append(exportRoots, root)
		}
		pendingExports = append(pendingExports, watchExportThread{
			id:           rec.ID,
			roots:        exportRoots,
			unheldCopies: unheldCopies,
		})
	}

	used, parseErr, cmdErr := streamHistoryList(ctx, env, base, history, func(r io.Reader) error {
		var err error
		schema, baseRoot, coverage.Complete, coverage.Skipped, err = parseThreadListStream(r, onThread)
		return err
	})
	if cmdErr != nil {
		w.lastFailed = true
		w.hasGate = false
		result.ReadFailed = true
		log.Printf("amq-board: history enumeration failed: %q", cmdErr.Error())
		gap(fmt.Sprintf("history enumeration failed (exit %d)", exitcode.GetExitCode(cmdErr)))
		return result, nil, nil, nil, nil
	}
	if parseErr != nil || schema != "amq/thread-list/v1" || filepath.Clean(baseRoot) != base {
		w.lastFailed = true
		w.hasGate = false
		result.ReadFailed = true
		gap("history enumeration schema or root not accepted")
		return result, nil, nil, nil, nil
	}
	if !coverage.Complete {
		gap(fmt.Sprintf("history enumeration skipped %d records", len(coverage.Skipped)))
	}
	recordInvalidMailboxGap(&result.Coverage, invalidNames)

	// Detect held rows not present in this bus enumeration (deleted, pruned, or
	// foreign namespace) without allocating a seen map on the common append-only path.
	var omitted map[string]bool
	if history != nil {
		baseCount := 0
		var baseXOR1, baseXOR2, baseSum uint64
		history.HistoryRange(func(m board.Message) bool {
			if !hasBaseKey(m.Key, base, m.ID) {
				if omitted == nil {
					omitted = map[string]bool{}
				}
				omitted[m.Key] = true
				return true
			}
			h1, h2 := hashKey128(keyHasher, &keyBuf, m.Key)
			baseCount++
			baseXOR1 ^= h1
			baseXOR2 ^= h2
			baseSum += mixKey64(h1)
			return true
		})
		if seenHeldCount != baseCount || seenHeldXOR1 != baseXOR1 || seenHeldXOR2 != baseXOR2 || seenHeldSum != baseSum {
			slices.SortFunc(seenHashes, compareHash128)
			history.HistoryRange(func(m board.Message) bool {
				if !hasBaseKey(m.Key, base, m.ID) {
					return true
				}
				h1, h2 := hashKey128(keyHasher, &keyBuf, m.Key)
				if !containsHash128(seenHashes, [2]uint64{h1, h2}) {
					if omitted == nil {
						omitted = map[string]bool{}
					}
					omitted[m.Key] = true
				}
				return true
			})
		}
	}

	var delta []board.Message
	for _, cu := range copyUpdates {
		full, err := history.HistoryLoad(ctx, cu.key)
		if err != nil {
			w.lastFailed = true
			w.hasGate = false
			result.ReadFailed = true
			gap("history message load failed: " + cu.key)
			return result, nil, nil, nil, nil
		}
		full.Copies = cu.copies
		delta = append(delta, full)
	}

	var blobs [][]byte
	if len(pendingExports) > 0 {
		exporter := newHistoryBatchExporter(base, used, 0, gap)
		exporter.watch = true
		exporting := 0
	acquire:
		for n, record := range pendingExports {
			if exporting >= 1000 || exporter.used >= 64<<20 {
				result.Coverage.Truncated += len(pendingExports) - n
				gap("history acquisition bound reached")
				break
			}
			exporting++
			for _, root := range record.roots {
				if exporter.exportRoot(ctx, env, record.id, root, record.unheldCopies) {
					break acquire
				}
			}
		}
		blobs = exporter.blobs
		for _, message := range exporter.exportedByID {
			delta = append(delta, message)
		}
	}
	sort.Slice(delta, func(i, j int) bool { return delta[i].Key < delta[j].Key })

	// Arm the directory-mtime gate only when the scan completed cleanly with no
	// delta or omissions against this generation, so a failed commit never hides
	// uncommitted history on the next pass.
	if result.Status == board.StatusOK && !result.ReadFailed && !result.Coverage.Partial() &&
		preOK && history != nil && gen != 0 && len(delta) == 0 && len(omitted) == 0 {
		w.lastBase = base
		w.lastGen = gen
		w.lastScan = now
		w.lastMaxMtime = preMaxMtime
		w.lastDirs = preDirs
		w.lastResult = result
		w.lastFailed = false
		w.hasGate = true
	} else {
		w.lastFailed = result.Status != board.StatusOK || result.ReadFailed
		w.hasGate = false
	}

	receipts, err := readAnswerReceiptsFromHistory(ctx, env, history, delta, omitted)
	if err != nil {
		w.lastFailed = true
		w.hasGate = false
		result.ReadFailed = true
		gap("history answer receipt envelope unreadable")
		return result, nil, nil, nil, nil
	}
	observed := &board.ObservedHistory{
		Base:    history,
		Delta:   delta,
		Omitted: omitted,
	}
	return result, delta, blobs, receipts, observed
}

func (w *WatchHistory) canSkipScan(base string, gen uint64, history board.HistoryReader, now time.Time, curDirs map[string]dirStat, curOK bool) bool {
	if !w.hasGate || w.lastFailed || !curOK || history == nil || gen == 0 {
		return false
	}
	if w.lastBase != base || w.lastGen != gen {
		return false
	}
	if now.Before(w.lastScan) || now.Sub(w.lastScan) >= watchHistoryReconcileInterval {
		return false
	}
	if !w.lastMaxMtime.IsZero() && w.lastScan.Before(w.lastMaxMtime.Add(watchHistoryMtimeGuard)) {
		return false
	}
	return dirsEqual(curDirs, w.lastDirs)
}

func statWatchDirs(base string) (map[string]dirStat, time.Time, bool) {
	info, err := os.Lstat(base)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, time.Time{}, false
	}
	baseID, err := fsq.StableTreeIdentityInfo(info)
	if err != nil {
		return nil, time.Time{}, false
	}
	dirs := map[string]dirStat{
		base: {mtime: info.ModTime(), size: info.Size(), id: baseID},
	}
	maxMtime := info.ModTime()
	recordStat := func(path string, optional bool) (os.FileInfo, bool) {
		st, err := os.Lstat(path)
		if err != nil {
			if optional && os.IsNotExist(err) {
				dirs[path] = dirStat{missing: true}
				return nil, true
			}
			return nil, false
		}
		if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return nil, false
		}
		id, err := fsq.StableTreeIdentityInfo(st)
		if err != nil {
			return nil, false
		}
		dirs[path] = dirStat{mtime: st.ModTime(), size: st.Size(), id: id}
		if st.ModTime().After(maxMtime) {
			maxMtime = st.ModTime()
		}
		return st, true
	}
	statRoot := func(root string) bool {
		agentsDir := fsq.AgentsRoot(root)
		st, ok := recordStat(agentsDir, true)
		if !ok {
			return false
		}
		if st == nil {
			return true
		}
		entries, err := os.ReadDir(agentsDir)
		if err != nil {
			return false
		}
		for _, entry := range entries {
			agentPath := filepath.Join(agentsDir, entry.Name())
			ast, err := os.Lstat(agentPath)
			if err != nil || ast.Mode()&os.ModeSymlink != 0 {
				return false
			}
			if !ast.IsDir() {
				continue
			}
			aid, err := fsq.StableTreeIdentityInfo(ast)
			if err != nil {
				return false
			}
			dirs[agentPath] = dirStat{mtime: ast.ModTime(), size: ast.Size(), id: aid}
			if ast.ModTime().After(maxMtime) {
				maxMtime = ast.ModTime()
			}
			for _, path := range []string{
				fsq.AgentInbox(root, entry.Name()),
				fsq.AgentInboxNew(root, entry.Name()),
				fsq.AgentInboxCur(root, entry.Name()),
				fsq.AgentOutbox(root, entry.Name()),
				fsq.AgentOutboxSent(root, entry.Name()),
			} {
				if _, ok := recordStat(path, true); !ok {
					return false
				}
			}
		}
		return true
	}
	if !statRoot(base) {
		return nil, time.Time{}, false
	}
	baseEntries, err := os.ReadDir(base)
	if err != nil {
		return nil, time.Time{}, false
	}
	for _, entry := range baseEntries {
		name := entry.Name()
		if name == "agents" || name == "meta" || name == "extensions" || name == "bridge" || strings.HasPrefix(name, ".") {
			continue
		}
		subPath := filepath.Join(base, name)
		st, err := os.Lstat(subPath)
		if err != nil || st.Mode()&os.ModeSymlink != 0 {
			return nil, time.Time{}, false
		}
		if !st.IsDir() {
			continue
		}
		sid, err := fsq.StableTreeIdentityInfo(st)
		if err != nil {
			return nil, time.Time{}, false
		}
		dirs[subPath] = dirStat{mtime: st.ModTime(), size: st.Size(), id: sid}
		if st.ModTime().After(maxMtime) {
			maxMtime = st.ModTime()
		}
		if !statRoot(subPath) {
			return nil, time.Time{}, false
		}
	}
	return dirs, maxMtime, true
}

func dirsEqual(a, b map[string]dirStat) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok || va.missing != vb.missing || va.size != vb.size || va.id != vb.id || !va.mtime.Equal(vb.mtime) {
			return false
		}
	}
	return true
}

type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

type parseStreamError struct{ err error }

func (e parseStreamError) Error() string { return e.err.Error() }
func (e parseStreamError) Unwrap() error { return e.err }

func streamHistoryList(ctx context.Context, env board.Env, base string, history board.HistoryReader, consume func(io.Reader) error) (int, error, error) {
	args := []string{"amq", "thread", "list", "--all-sessions", "--json"}
	runOne := func(runner board.Runner, argv []string) (int, error, error) {
		if sr, ok := runner.(board.StreamRunner); ok {
			var cr countingReader
			err := sr.RunStream(ctx, env.Dir, argv, 64<<20, func(r io.Reader) error {
				cr.r = r
				if perr := consume(&cr); perr != nil {
					return parseStreamError{err: perr}
				}
				return nil
			})
			if err != nil {
				var pe parseStreamError
				if errors.As(err, &pe) {
					return cr.n, pe.err, nil
				}
				return cr.n, nil, err
			}
			return cr.n, nil, nil
		}
		raw, err := runner.RunLimited(ctx, env.Dir, argv, 64<<20)
		if err != nil {
			return len(raw), nil, err
		}
		return len(raw), consume(bytes.NewReader(raw)), nil
	}
	if input, ok := env.Run.(board.InputRunner); ok && history != nil {
		if reader := newHistoryKnownEntriesReader(base, history); reader != nil {
			hinted := append(append([]string(nil), args...), "--known-entries", "-")
			used, parseErr, cmdErr := runOne(input.WithInput(reader), hinted)
			reader.Close()
			if cmdErr == nil || exitcode.GetExitCode(cmdErr) != exitcode.ExitUsage || !strings.HasSuffix(cmdErr.Error(), "flag provided but not defined: -known-entries") {
				return used, parseErr, cmdErr
			}
			fmt.Fprintln(os.Stderr, "amq-board: amq lacks --known-entries; scanning history headers")
		}
	}
	return runOne(env.Run, args)
}

type historyKnownEntriesReader struct {
	base string
	next func() (board.Message, bool)
	stop func()
	done bool
	buf  []byte
	pos  int
}

func newHistoryKnownEntriesReader(base string, history board.HistoryReader) *historyKnownEntriesReader {
	next, stop := iter.Pull(history.HistoryRange)
	r := &historyKnownEntriesReader{
		base: base,
		next: next,
		stop: stop,
		buf:  make([]byte, 0, 4096),
	}
	if !r.fill() {
		r.Close()
		return nil
	}
	return r
}

func (r *historyKnownEntriesReader) fill() bool {
	r.buf = r.buf[:0]
	r.pos = 0
	for len(r.buf) < 4096 {
		msg, ok := r.next()
		if !ok {
			r.done = true
			break
		}
		if !hasBaseKey(msg.Key, r.base, msg.ID) {
			continue
		}
		if !(thread.KnownEntry{ID: msg.ID, Thread: msg.Thread, Created: msg.Created}).Valid() {
			continue
		}
		r.buf = appendKnownEntryLine(r.buf, msg.ID, msg.Thread, msg.Created)
	}
	return len(r.buf) > 0
}

func (r *historyKnownEntriesReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.pos >= len(r.buf) {
		if r.done || !r.fill() {
			return 0, io.EOF
		}
	}
	n := copy(p, r.buf[r.pos:])
	r.pos += n
	return n, nil
}

func (r *historyKnownEntriesReader) Close() {
	if r.stop != nil {
		r.stop()
		r.stop = nil
	}
}

func parseThreadListStream(r io.Reader, onThread func(watchThreadRecord)) (schema, baseRoot string, complete bool, skipped []json.RawMessage, err error) {
	dec := json.NewDecoder(r)
	tok, err := dec.Token()
	if err != nil {
		return "", "", false, nil, err
	}
	if tok != json.Delim('{') {
		return "", "", false, nil, errors.New("expected JSON object")
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return "", "", false, nil, err
		}
		key, ok := keyTok.(string)
		if !ok {
			return "", "", false, nil, errors.New("expected JSON object key")
		}
		switch key {
		case "schema":
			if err := dec.Decode(&schema); err != nil {
				return "", "", false, nil, err
			}
		case "base_root":
			if err := dec.Decode(&baseRoot); err != nil {
				return "", "", false, nil, err
			}
		case "coverage":
			var cov struct {
				Complete bool              `json:"complete"`
				Skipped  []json.RawMessage `json:"skipped"`
			}
			if err := dec.Decode(&cov); err != nil {
				return "", "", false, nil, err
			}
			complete, skipped = cov.Complete, cov.Skipped
		case "threads":
			t, err := dec.Token()
			if err != nil {
				return "", "", false, nil, err
			}
			if t == nil {
				continue
			}
			if t != json.Delim('[') {
				return "", "", false, nil, errors.New("expected threads array")
			}
			for dec.More() {
				var rec watchThreadRecord
				if err := dec.Decode(&rec); err != nil {
					return "", "", false, nil, err
				}
				onThread(rec)
			}
			if _, err := dec.Token(); err != nil {
				return "", "", false, nil, err
			}
		default:
			var discard json.RawMessage
			if err := dec.Decode(&discard); err != nil {
				return "", "", false, nil, err
			}
		}
	}
	if _, err := dec.Token(); err != nil {
		return "", "", false, nil, err
	}
	if extra, err := dec.Token(); err != io.EOF {
		if err != nil {
			return "", "", false, nil, err
		}
		return "", "", false, nil, fmt.Errorf("unexpected trailing JSON token %v", extra)
	}
	return schema, baseRoot, complete, skipped, nil
}

func sameMessageCopies(a, b []board.MessageCopy) bool {
	if len(a) != len(b) {
		return false
	}
	if len(a) == 0 {
		return true
	}
	if len(a) == 1 {
		return a[0].Root == b[0].Root && a[0].Session == b[0].Session && slices.Equal(a[0].Agents, b[0].Agents)
	}
	// DigestFacts sorts copies by (Root, Session), so pure order differences
	// between stored and enumerated copies are not a fact change.
	matched := uint64(0)
	var matchedBig []bool
	if len(b) > 64 {
		matchedBig = make([]bool, len(b))
	}
	for i := range a {
		found := false
		for j := range b {
			if matchedBig != nil {
				if matchedBig[j] {
					continue
				}
			} else if matched&(1<<uint(j)) != 0 {
				continue
			}
			if a[i].Root == b[j].Root && a[i].Session == b[j].Session && slices.Equal(a[i].Agents, b[j].Agents) {
				if matchedBig != nil {
					matchedBig[j] = true
				} else {
					matched |= 1 << uint(j)
				}
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func cloneMessageCopies(in []board.MessageCopy) []board.MessageCopy {
	out := make([]board.MessageCopy, len(in))
	for i := range in {
		out[i] = board.MessageCopy{
			Root:    in[i].Root,
			Session: in[i].Session,
			Agents:  slices.Clip(append([]string(nil), in[i].Agents...)),
		}
	}
	return out
}

func hashKey128(h hash.Hash, buf *[]byte, key string) (uint64, uint64) {
	h.Reset()
	*buf = append((*buf)[:0], key...)
	_, _ = h.Write(*buf)
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return binary.LittleEndian.Uint64(sum[0:8]), binary.LittleEndian.Uint64(sum[8:16])
}

func mixKey64(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

func compareHash128(a, b [2]uint64) int {
	return cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1]))
}

func containsHash128(sorted [][2]uint64, target [2]uint64) bool {
	_, found := slices.BinarySearchFunc(sorted, target, compareHash128)
	return found
}

type watchEnvelopeReader interface {
	HistoryEnvelope(ctx context.Context, key string) (board.Message, error)
}

func loadWatchEnvelope(ctx context.Context, history board.HistoryReader, key string) (board.Message, error) {
	if er, ok := history.(watchEnvelopeReader); ok {
		return er.HistoryEnvelope(ctx, key)
	}
	return history.HistoryLoad(ctx, key)
}

// readAnswerReceiptsFromHistory mirrors readAnswerReceipts while reading only
// metadata on the common path and loading full message fields on demand for
// <12h owner answers and their referenced questions.
func readAnswerReceiptsFromHistory(
	ctx context.Context,
	env board.Env,
	history board.HistoryReader,
	delta []board.Message,
	omitted map[string]bool,
) (map[string]board.AnswerReceipt, error) {
	cutoff := env.Now().Add(-12 * time.Hour)
	out := map[string]board.AnswerReceipt{}

	var deltaByKey map[string]int
	if len(delta) > 0 {
		deltaByKey = make(map[string]int, len(delta))
		for i := range delta {
			deltaByKey[delta[i].Key] = i
		}
	}

	var candidates []board.Message
	for i := range delta {
		m := &delta[i]
		if !isRecentAnswerCandidate(m, cutoff) {
			continue
		}
		candidates = append(candidates, *m)
	}
	var loadErr error
	if history != nil {
		history.HistoryRange(func(m board.Message) bool {
			if omitted[m.Key] {
				return true
			}
			if _, inDelta := deltaByKey[m.Key]; inDelta {
				return true
			}
			if m.Kind != "answer" || m.From != "user" || len(m.Copies) == 0 {
				return true
			}
			created, err := time.Parse(time.RFC3339Nano, m.Created)
			if err != nil || created.Before(cutoff) {
				return true
			}
			full, err := loadWatchEnvelope(ctx, history, m.Key)
			if err != nil {
				loadErr = err
				return false
			}
			if len(full.To) != 1 || len(full.Refs) == 0 {
				return true
			}
			if len(full.Copies) == 0 {
				full.Copies = m.Copies
			}
			candidates = append(candidates, full)
			return true
		})
	}
	if loadErr != nil {
		return nil, loadErr
	}
	if len(candidates) == 0 {
		return out, nil
	}

	isUserQuestion := func(ns, id string) (bool, error) {
		qKey := ns + "#" + id
		if idx, inDelta := deltaByKey[qKey]; inDelta {
			q := &delta[idx]
			return q.Kind == "question" && slices.Contains(q.To, "user"), nil
		}
		if history == nil || omitted[qKey] {
			return false, nil
		}
		meta, ok := history.HistoryMeta(qKey)
		if !ok || meta.Kind != "question" {
			return false, nil
		}
		full, err := loadWatchEnvelope(ctx, history, qKey)
		if err != nil {
			return false, err
		}
		return full.Kind == "question" && slices.Contains(full.To, "user"), nil
	}

	for _, message := range candidates {
		okQ, err := isUserQuestion(message.Namespace, message.Refs[len(message.Refs)-1])
		if err != nil {
			return nil, err
		}
		if !okQ {
			continue
		}
		if receipt, ok := lookupDrainedAnswerReceipt(ctx, env, message); ok {
			out[message.Key] = receipt
		}
	}
	return out, nil
}
