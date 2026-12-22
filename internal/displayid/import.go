package displayid

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Assignment binds one imported number to one canonical record.
type Assignment struct {
	Kind   Kind
	Number uint64
	Target Target
}

type importBatchState struct {
	SHA256     string            `json:"sha256"`
	Max        map[string]uint64 `json:"max"`
	ReservedAt string            `json:"reserved_at"`
}

type assignmentIdentity struct {
	kind   Kind
	number uint64
}

// ImportTime returns the fixed ID timestamp of a pending bundle. A new or
// completed bundle gets a candidate time; completed records reuse their stored
// ID timestamps during import planning.
func ImportTime(base *fsq.DeliveryRoot, digest string) (time.Time, error) {
	digest, err := importDigest(digest)
	if err != nil {
		return time.Time{}, err
	}
	doc, _, _, err := readImportWriter(base, true)
	if err != nil {
		return time.Time{}, err
	}
	if doc.ImportPending && doc.ImportBatch != nil && doc.ImportBatch.ReservedAt != "" && doc.ImportBatch.SHA256 == digest {
		reserved, err := time.Parse(time.RFC3339Nano, doc.ImportBatch.ReservedAt)
		if err != nil {
			return time.Time{}, errorf("unavailable", "invalid_import_time", "%s", doc.ImportBatch.ReservedAt)
		}
		return reserved.UTC(), nil
	}
	return time.Now().UTC(), nil
}

// ImportPending reports whether digest names the current pending reservation.
func ImportPending(base *fsq.DeliveryRoot, digest string) (bool, error) {
	digest, err := importDigest(digest)
	if err != nil {
		return false, err
	}
	doc, _, _, err := readImportWriter(base, true)
	if err != nil {
		return false, err
	}
	return doc.ImportPending && doc.ImportBatch != nil && doc.ImportBatch.SHA256 == digest, nil
}

// Reserve marks one complete import bundle pending before any canonical
// record is committed. Native allocation defers until completion.
func Reserve(base *fsq.DeliveryRoot, digest string, assignments []Assignment, observed map[Kind]uint64, reservedAt time.Time) error {
	digest, err := importDigest(digest)
	if err != nil {
		return err
	}
	if reservedAt.IsZero() {
		return errorf("malformed", "invalid_import_time", "zero timestamp")
	}
	reservedAt = reservedAt.UTC()
	return withAliasLock(base, func() error {
		doc, raw, _, err := readImportWriter(base, true)
		if err != nil {
			return err
		}
		maxima, err := validateAssignments(doc, assignments)
		if err != nil {
			return err
		}
		mergeObservedMaxima(maxima, observed)
		if !doc.ImportPending && assignmentsPresent(doc, assignments) && observedCovered(doc.Next, observed) {
			return nil
		}
		if doc.ImportPending {
			if doc.ImportBatch != nil && doc.ImportBatch.SHA256 == digest && equalMaxima(doc.ImportBatch.Max, maxima) && doc.ImportBatch.ReservedAt == reservedAt.Format(time.RFC3339Nano) {
				return nil
			}
			return errorf("unavailable", "import_pending", "%s", SidecarPath)
		}
		advanceNext(&doc, maxima)
		doc.ImportPending = true
		doc.ImportBatch = &importBatchState{SHA256: digest, Max: maxStrings(maxima), ReservedAt: reservedAt.Format(time.RFC3339Nano)}
		return writeImportWriter(base, raw, doc)
	})
}

func assignmentsPresent(doc writerDocument, assignments []Assignment) bool {
	for _, assignment := range assignments {
		alias, err := importAlias(assignment.Kind, assignment.Number)
		if err != nil || doc.Aliases[assignment.Kind][alias] != assignment.Target {
			return false
		}
	}
	return true
}

// ImportBatch validates the pending digest and commits aliases, counters, and
// pending=false in one rename.
func ImportBatch(base *fsq.DeliveryRoot, digest string, assignments []Assignment, observed map[Kind]uint64) error {
	digest, err := importDigest(digest)
	if err != nil {
		return err
	}
	return withAliasLock(base, func() error {
		doc, raw, found, err := readImportWriter(base, false)
		if err != nil {
			return err
		}
		if found && !doc.ImportPending && assignmentsPresent(doc, assignments) && observedCovered(doc.Next, observed) {
			return nil
		}
		if !found || !doc.ImportPending || doc.ImportBatch == nil {
			return errorf("unavailable", "import_not_pending", "%s", SidecarPath)
		}
		if doc.ImportBatch.SHA256 != digest {
			return errorf("collision", "import_digest_mismatch", "%s", digest)
		}
		maxima, err := validateAssignments(doc, assignments)
		if err != nil {
			return err
		}
		mergeObservedMaxima(maxima, observed)
		if !equalMaxima(doc.ImportBatch.Max, maxima) {
			return errorf("collision", "import_batch_mismatch", "%s", digest)
		}
		for _, assignment := range assignments {
			alias, err := importAlias(assignment.Kind, assignment.Number)
			if err != nil {
				return err
			}
			if doc.Aliases[assignment.Kind] == nil {
				doc.Aliases[assignment.Kind] = map[string]Target{}
			}
			doc.Aliases[assignment.Kind][alias] = assignment.Target
		}
		advanceNext(&doc, maxima)
		doc.ImportPending = false
		doc.ImportBatch = nil
		return writeImportWriter(base, raw, doc)
	})
}

func observedCovered(next map[string]uint64, observed map[Kind]uint64) bool {
	for kind, number := range observed {
		if next[string(kind)] <= number {
			return false
		}
	}
	return true
}

func mergeObservedMaxima(maxima, observed map[Kind]uint64) {
	for kind, number := range observed {
		if (kind == KindOwnerRecord || kind == KindStandingOrder) && number > maxima[kind] {
			maxima[kind] = number
		}
	}
}

func importDigest(value string) (string, error) {
	if len(value) != 64 {
		return "", errorf("malformed", "invalid_import_digest", "%q", value)
	}
	decoded, err := hex.DecodeString(value)
	if err != nil || len(decoded) != 32 {
		return "", errorf("malformed", "invalid_import_digest", "%q", value)
	}
	return strings.ToLower(value), nil
}

func readImportWriter(base *fsq.DeliveryRoot, allowMissing bool) (writerDocument, map[string]json.RawMessage, bool, error) {
	doc := writerDocument{Schema: schema, Aliases: map[Kind]map[string]Target{}, Next: map[string]uint64{}}
	data, err := readSidecar(base)
	if err != nil {
		if allowMissing && ErrorReason(err) == "not_initialized" {
			return doc, map[string]json.RawMessage{}, false, nil
		}
		return writerDocument{}, nil, false, err
	}
	if _, err := Decode(data); err != nil {
		return writerDocument{}, nil, false, err
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return writerDocument{}, nil, false, errorf("unavailable", "unreadable", "%v", err)
	}
	if doc.Aliases == nil {
		doc.Aliases = map[Kind]map[string]Target{}
	}
	if doc.Next == nil {
		doc.Next = map[string]uint64{}
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return writerDocument{}, nil, false, errorf("unavailable", "unreadable", "%v", err)
	}
	return doc, raw, true, nil
}

func validateAssignments(doc writerDocument, assignments []Assignment) (map[Kind]uint64, error) {
	numbers := map[Kind]map[uint64]Target{}
	targets := map[Target]assignmentIdentity{}
	for _, kind := range kinds {
		numbers[kind] = map[uint64]Target{}
		for storedAlias, target := range doc.Aliases[kind] {
			_, number, _, err := Parse(storedAlias)
			if err != nil {
				return nil, err
			}
			numbers[kind][number] = target
			targets[target] = assignmentIdentity{kind: kind, number: number}
		}
	}
	maxima := map[Kind]uint64{}
	for _, assignment := range assignments {
		if assignment.Number == 0 || (assignment.Kind != KindOwnerRecord && assignment.Kind != KindStandingOrder) {
			return nil, errorf("collision", "invalid_import_assignment", "%s %d", assignment.Kind, assignment.Number)
		}
		if err := validateTarget(assignment.Target); err != nil {
			return nil, err
		}
		identity := assignmentIdentity{kind: assignment.Kind, number: assignment.Number}
		if target, found := numbers[assignment.Kind][assignment.Number]; found && target != assignment.Target {
			if !SameImportSuffix(target.ID, assignment.Target.ID) {
				return nil, errorf("collision", "duplicate_number", "%s %d", assignment.Kind, assignment.Number)
			}
			// An older board could prune the imported evidence and keep the
			// alias. Reuse its target so replay restores the record under the
			// stable alias instead of minting a new timestamp.
			assignment.Target = target
			targets[target] = identity
			continue
		}
		if previous, found := targets[assignment.Target]; found && previous != identity {
			return nil, errorf("collision", "duplicate_target", "%s %d", assignment.Kind, assignment.Number)
		}
		numbers[assignment.Kind][assignment.Number] = assignment.Target
		targets[assignment.Target] = identity
		if assignment.Number > maxima[assignment.Kind] {
			maxima[assignment.Kind] = assignment.Number
		}
	}
	for kind := range numbers {
		for number := range numbers[kind] {
			if number > maxima[kind] {
				maxima[kind] = number
			}
		}
	}
	return maxima, nil
}

// ImportedAliasTargets returns the base-root targets of standing-order
// aliases whose canonical IDs carry an import identity suffix, keyed by that
// suffix. An older board could prune imported evidence while keeping these
// aliases; planning reuses the targets to restore the records. A missing
// sidecar is an empty map; an unreadable one stays an error.
func ImportedAliasTargets(root *fsq.DeliveryRoot) (map[string]Target, error) {
	data, err := readSidecar(root)
	if err != nil {
		if ErrorReason(err) == "not_initialized" {
			return map[string]Target{}, nil
		}
		return nil, err
	}
	if _, err := Decode(data); err != nil {
		return nil, err
	}
	var doc writerDocument
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, errorf("unavailable", "unreadable", "%v", err)
	}
	targets := map[string]Target{}
	for _, target := range doc.Aliases[KindStandingOrder] {
		if target.Root != "base" {
			continue
		}
		if _, suffix, found := strings.Cut(target.ID, "_import_"); found {
			targets["_import_"+suffix] = target
		}
	}
	return targets, nil
}

// SameImportSuffix reports whether two canonical IDs name the same imported
// record: identical `_import_` identity suffixes with possibly different ID
// timestamps. IDs without the marker never match.
func SameImportSuffix(a, b string) bool {
	if a == b {
		return false
	}
	_, sa, aok := strings.Cut(a, "_import_")
	_, sb, bok := strings.Cut(b, "_import_")
	return aok && bok && sa == sb
}

func advanceNext(doc *writerDocument, maxima map[Kind]uint64) {
	if doc.Next == nil {
		doc.Next = map[string]uint64{}
	}
	for _, kind := range kinds {
		maximum := maxima[kind]
		if maximum == ^uint64(0) {
			continue
		}
		if doc.Next[string(kind)] <= maximum {
			doc.Next[string(kind)] = maximum + 1
		}
		if doc.Next[string(kind)] == 0 {
			doc.Next[string(kind)] = 1
		}
	}
}

func importAlias(kind Kind, number uint64) (string, error) {
	if kind == KindOwnerRecord {
		return fmt.Sprintf("OR-%04d", number), nil
	}
	if kind == KindStandingOrder {
		return fmt.Sprintf("S%d", number), nil
	}
	return "", errorf("collision", "invalid_import_assignment", "%s %d", kind, number)
}

func maxStrings(maxima map[Kind]uint64) map[string]uint64 {
	out := make(map[string]uint64, len(maxima))
	for kind, number := range maxima {
		out[string(kind)] = number
	}
	return out
}

func equalMaxima(stored map[string]uint64, current map[Kind]uint64) bool {
	for kind, number := range current {
		if stored[string(kind)] != number {
			return false
		}
	}
	for kind, number := range stored {
		if current[Kind(kind)] != number {
			return false
		}
	}
	return true
}

func writeImportWriter(base *fsq.DeliveryRoot, raw map[string]json.RawMessage, doc writerDocument) error {
	data, err := encodeWriterDocument(raw, doc)
	if err != nil {
		return errorf("unavailable", "unwritable", "%v", err)
	}
	if len(data) > MaxSidecarSize {
		return errorf("unavailable", "too_large", "%s", SidecarPath)
	}
	if _, err := base.WriteFileAtomic(path.Dir(SidecarPath), path.Base(SidecarPath), data, 0o600); err != nil {
		return errorf("unavailable", "unwritable", "%v", err)
	}
	return nil
}
