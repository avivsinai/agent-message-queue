package displayid

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const backfillPlanSchema = "amq/owner-backfill-plan/v1"

// BackfillRecord is one canonical native or imported owner record. Created and
// Target.Root make the deterministic order explicit across base and sessions.
type BackfillRecord struct {
	Kind       Kind
	Target     Target
	Created    time.Time
	Imported   bool
	SkipReason string
}

// BackfillAssignment is one proposed stable alias. It contains no record words.
type BackfillAssignment struct {
	Created string `json:"created"`
	Root    string `json:"root"`
	ID      string `json:"id"`
	Kind    Kind   `json:"kind"`
	Alias   string `json:"alias"`
}

// BackfillKindSummary describes existing and proposed aliases for one kind.
type BackfillKindSummary struct {
	ExistingImported int    `json:"existing_imported"`
	ExistingNative   int    `json:"existing_native"`
	Backfill         int    `json:"backfill"`
	First            string `json:"first,omitempty"`
	Last             string `json:"last,omitempty"`
	NextAfter        uint64 `json:"next_after"`
}

// BackfillSkipped names evidence excluded from numbering and its reason.
type BackfillSkipped struct {
	Root   string `json:"root"`
	ID     string `json:"id,omitempty"`
	Reason string `json:"reason"`
}

// BackfillPlan is the owner preview and, after confirmation, the commit result.
type BackfillPlan struct {
	Schema          string                       `json:"schema"`
	DryRun          bool                         `json:"dry_run"`
	PlanSHA256      string                       `json:"plan_sha256"`
	Ordering        string                       `json:"ordering"`
	StartsNumbering bool                         `json:"starts_numbering"`
	Kinds           map[Kind]BackfillKindSummary `json:"kinds"`
	Assignments     []BackfillAssignment         `json:"assignments"`
	Skipped         []BackfillSkipped            `json:"skipped,omitempty"`
	document        writerDocument
	raw             map[string]json.RawMessage
	found           bool
}

// Backfill computes the same deterministic plan for preview and confirmation.
// Confirmation scans before the alias lock and rechecks history names under it.
// Changed history is scanned again only after releasing that lock. One atomic
// write commits the sidecar. Existing and imported aliases never change.
func Backfill(base *fsq.DeliveryRoot, confirmDigest string, snapshot func() ([]BackfillRecord, error), unchanged func() (bool, error)) (BackfillPlan, error) {
	if confirmDigest == "" {
		records, err := snapshot()
		if err != nil {
			return BackfillPlan{}, errorf("unavailable", "unreadable", "%v", err)
		}
		return buildBackfillPlan(base, true, records)
	}
	normalized, err := importDigest(confirmDigest)
	if err != nil {
		return BackfillPlan{}, errorf("malformed", "invalid_confirm_digest", "%q", confirmDigest)
	}
	records, err := snapshot()
	if err != nil {
		return BackfillPlan{}, errorf("unavailable", "unreadable", "%v", err)
	}
	var plan BackfillPlan
	for attempt := 0; attempt < 3; attempt++ {
		retry := false
		err = withAliasLock(base, func() error {
			same, err := unchanged()
			if err != nil {
				return errorf("unavailable", "unreadable", "%v", err)
			}
			if !same {
				retry = true
				return nil
			}
			plan, err = buildBackfillPlan(base, false, records)
			if err != nil {
				return err
			}
			if plan.PlanSHA256 != normalized {
				return errorf("collision", "plan_changed", "run backfill --dry-run again")
			}
			if plan.found && len(plan.Assignments) == 0 {
				return nil
			}
			return writeImportWriter(base, plan.raw, plan.document)
		})
		if err != nil {
			return plan, err
		}
		if !retry {
			return plan, nil
		}
		if attempt == 2 {
			break
		}
		records, err = snapshot()
		if err != nil {
			return BackfillPlan{}, errorf("unavailable", "unreadable", "%v", err)
		}
	}
	return BackfillPlan{}, errorf("unavailable", "history_changed", "history kept changing; run backfill --dry-run again")
}

func buildBackfillPlan(base *fsq.DeliveryRoot, dryRun bool, records []BackfillRecord) (BackfillPlan, error) {
	read := readSidecar
	if dryRun { // The preview runs without the alias lock.
		read = Read
	}
	doc, raw, found, err := readImportWriter(base, read, true)
	if err != nil {
		return BackfillPlan{}, err
	}
	if doc.ImportPending {
		return BackfillPlan{}, errorf("unavailable", "import_pending", "%s; rerun amq instruction import with the pending bundle first", SidecarPath)
	}
	initialAliases := cloneAliases(doc.Aliases)
	initialNext := cloneNext(doc.Next)
	existing := map[Target]Kind{}
	maxima := map[Kind]uint64{}
	for _, kind := range kinds {
		for alias, target := range doc.Aliases[kind] {
			_, number, _, err := Parse(alias)
			if err != nil {
				return BackfillPlan{}, err
			}
			if number > maxima[kind] {
				maxima[kind] = number
			}
			existing[target] = kind
		}
	}
	advanceNext(&doc, maxima)
	for _, kind := range kinds {
		if doc.Next[string(kind)] <= maxima[kind] {
			return BackfillPlan{}, errorf("unavailable", "invalid_counter", "%s must exceed %d", kind, maxima[kind])
		}
	}
	plan := BackfillPlan{
		Schema: backfillPlanSchema, DryRun: dryRun, Ordering: "created_then_id_append_after_existing",
		StartsNumbering: !found,
		Kinds:           map[Kind]BackfillKindSummary{}, Assignments: []BackfillAssignment{},
		document: doc, raw: raw, found: found,
	}
	for _, kind := range kinds {
		plan.Kinds[kind] = BackfillKindSummary{}
	}
	missing := make([]BackfillRecord, 0)
	seenRecords := map[Target]struct{}{}
	for _, record := range records {
		if record.SkipReason != "" {
			plan.Skipped = append(plan.Skipped, BackfillSkipped{Root: record.Target.Root, ID: record.Target.ID, Reason: record.SkipReason})
			continue
		}
		if record.Kind != KindOwnerRecord && record.Kind != KindStandingOrder {
			return BackfillPlan{}, errorf("collision", "invalid_record_kind", "%q", record.Kind)
		}
		if err := validateTarget(record.Target); err != nil {
			return BackfillPlan{}, err
		}
		if _, found := seenRecords[record.Target]; found {
			return BackfillPlan{}, errorf("collision", "duplicate_record", "%s %s", record.Target.Root, record.Target.ID)
		}
		seenRecords[record.Target] = struct{}{}
		existingKind, numbered := existing[record.Target]
		if numbered && existingKind != record.Kind {
			return BackfillPlan{}, errorf("collision", "alias_kind_mismatch", "%s %s", record.Target.Root, record.Target.ID)
		}
		summary := plan.Kinds[record.Kind]
		if record.Imported {
			if !numbered {
				return BackfillPlan{}, errorf("collision", "import_alias_missing", "%s %s; rerun the import", record.Target.Root, record.Target.ID)
			}
			summary.ExistingImported++
			plan.Kinds[record.Kind] = summary
			continue
		}
		if numbered {
			summary.ExistingNative++
			plan.Kinds[record.Kind] = summary
			continue
		}
		missing = append(missing, record)
	}
	sort.Slice(missing, func(i, j int) bool {
		if !missing[i].Created.Equal(missing[j].Created) {
			return missing[i].Created.Before(missing[j].Created)
		}
		if missing[i].Target.ID != missing[j].Target.ID {
			return missing[i].Target.ID < missing[j].Target.ID
		}
		return missing[i].Target.Root < missing[j].Target.Root
	})
	for _, record := range missing {
		key := string(record.Kind)
		number := doc.Next[key]
		if number == 0 || number == ^uint64(0) {
			return BackfillPlan{}, errorf("unavailable", "invalid_counter", "%s is exhausted", key)
		}
		alias, err := importAlias(record.Kind, number)
		if err != nil {
			return BackfillPlan{}, err
		}
		if doc.Aliases[record.Kind] == nil {
			doc.Aliases[record.Kind] = map[string]Target{}
		}
		doc.Aliases[record.Kind][alias] = record.Target
		doc.Next[key] = number + 1
		assignment := BackfillAssignment{
			Created: record.Created.UTC().Format(time.RFC3339Nano), Root: record.Target.Root,
			ID: record.Target.ID, Kind: record.Kind, Alias: alias,
		}
		plan.Assignments = append(plan.Assignments, assignment)
		summary := plan.Kinds[record.Kind]
		summary.Backfill++
		if summary.First == "" {
			summary.First = alias
		}
		summary.Last = alias
		plan.Kinds[record.Kind] = summary
	}
	for _, kind := range kinds {
		summary := plan.Kinds[kind]
		summary.NextAfter = doc.Next[string(kind)]
		plan.Kinds[kind] = summary
	}
	sort.Slice(plan.Skipped, func(i, j int) bool {
		if plan.Skipped[i].Root != plan.Skipped[j].Root {
			return plan.Skipped[i].Root < plan.Skipped[j].Root
		}
		if plan.Skipped[i].ID != plan.Skipped[j].ID {
			return plan.Skipped[i].ID < plan.Skipped[j].ID
		}
		return plan.Skipped[i].Reason < plan.Skipped[j].Reason
	})
	digest, err := json.Marshal(struct {
		Aliases map[Kind]map[string]Target `json:"aliases"`
		Next    map[string]uint64          `json:"next"`
		Starts  bool                       `json:"starts_numbering"`
		Records []BackfillAssignment       `json:"assignments"`
		Skipped []BackfillSkipped          `json:"skipped"`
	}{Aliases: initialAliases, Next: initialNext, Starts: !found, Records: plan.Assignments, Skipped: plan.Skipped})
	if err != nil {
		return BackfillPlan{}, errorf("unavailable", "unreadable", "%v", err)
	}
	sum := sha256.Sum256(digest)
	plan.PlanSHA256 = hex.EncodeToString(sum[:])
	encoded, err := encodeWriterDocument(raw, doc)
	if err != nil {
		return BackfillPlan{}, errorf("unavailable", "unwritable", "%v", err)
	}
	if len(encoded) > MaxSidecarSize {
		return BackfillPlan{}, errorf("unavailable", "too_large", "%s", SidecarPath)
	}
	plan.document = doc
	return plan, nil
}

func cloneAliases(input map[Kind]map[string]Target) map[Kind]map[string]Target {
	out := make(map[Kind]map[string]Target, len(input))
	for kind, aliases := range input {
		out[kind] = make(map[string]Target, len(aliases))
		for alias, target := range aliases {
			out[kind][alias] = target
		}
	}
	return out
}

func cloneNext(input map[string]uint64) map[string]uint64 {
	out := make(map[string]uint64, len(input))
	for kind, next := range input {
		out[kind] = next
	}
	return out
}
