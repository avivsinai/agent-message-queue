package instruction

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const (
	importRoleWithdrawal           = "withdrawal"
	standingScopeAll               = "all"
	standingOrderFreshHistoryLabel = "standing-order-fresh-history"
)

type standingOrderImportState struct {
	raw           map[string][]byte
	withdrawalRaw map[string][]byte
	withdrawn     map[string]bool
	freshHistory  map[string]bool
	imported      map[string]string
}

func standingOrderAliasNumber(alias string) (uint64, bool) {
	kind, number, _, err := displayid.Parse(alias)
	return number, err == nil && kind == displayid.KindStandingOrder
}

func importRecordNumber(record ImportRecord) (uint64, error) {
	if record.Kind == ImportKindStandingOrder {
		number, ok := standingOrderAliasNumber(record.LegacyID)
		if !ok || record.Number < 1 || number != uint64(record.Number) {
			return 0, fmt.Errorf("legacy ID %q and number %d disagree", record.LegacyID, record.Number)
		}
		return number, nil
	}
	return importOwnerNumber(record)
}

func validateStandingOrderImportRecord(record ImportRecord, seen map[string]bool, exportedAt time.Time) error {
	number, err := importRecordNumber(record)
	if err != nil {
		return err
	}
	key := record.Kind + ":" + strconv.FormatUint(number, 10)
	if seen[key] {
		return fmt.Errorf("duplicate standing-order number %d", number)
	}
	seen[key] = true
	createdAt, err := importTime(record.CreatedAt)
	if err != nil || createdAt.After(exportedAt) {
		return fmt.Errorf("%s: created_at must be at or before exported_at", record.LegacyID)
	}
	if record.RecordKind != TypeStandingOrder {
		return fmt.Errorf("%s: unsupported record_kind %q", record.LegacyID, record.RecordKind)
	}
	if record.State != "active" && record.State != "withdrawn" && record.State != "replaced" {
		return fmt.Errorf("%s: unsupported standing-order state %q", record.LegacyID, record.State)
	}
	if strings.TrimSpace(record.Words) == "" {
		return fmt.Errorf("%s: words are required", record.LegacyID)
	}
	if err := validateStandingOrderScope(record.Scope); err != nil {
		return fmt.Errorf("%s: %v", record.LegacyID, err)
	}
	if len(record.Gate) > 128 || strings.ContainsFunc(record.Gate, format.IsControl) {
		return fmt.Errorf("%s: invalid gate", record.LegacyID)
	}
	if record.State == "replaced" && record.SuccessorLegacyID == "" || record.State != "replaced" && record.SuccessorLegacyID != "" {
		return fmt.Errorf("%s: successor_legacy_id is required only for replaced state", record.LegacyID)
	}
	if record.SuccessorLegacyID != "" {
		successor, ok := standingOrderAliasNumber(record.SuccessorLegacyID)
		if !ok {
			return fmt.Errorf("%s: successor_legacy_id %q is not a standing-order alias", record.LegacyID, record.SuccessorLegacyID)
		}
		if successor == number {
			return fmt.Errorf("%s: cannot replace itself", record.LegacyID)
		}
	}
	if record.State == "active" && record.ClosedAt != "" {
		return fmt.Errorf("%s: closed_at is valid only for withdrawn or replaced state", record.LegacyID)
	}
	if record.State != "active" {
		if record.ClosedAt == "" {
			return fmt.Errorf("%s: closed_at is required for %s state", record.LegacyID, record.State)
		}
		if err := validateOptionalImportTime(record.ClosedAt, createdAt, exportedAt); err != nil {
			return fmt.Errorf("%s: closed_at: %w", record.LegacyID, err)
		}
	}
	if record.Accepted || record.DeviationReason != "" || len(record.Promises) != 0 {
		return fmt.Errorf("%s: owner-record lifecycle fields do not belong to a standing order", record.LegacyID)
	}
	if !json.Valid([]byte(record.SourceRecord)) || Digest(record.SourceRecord) != record.SourceRecordSHA256 {
		return fmt.Errorf("%s: source_record or its SHA-256 is invalid", record.LegacyID)
	}
	return nil
}

func validateStandingOrderScope(scope string) error {
	if scope == standingScopeAll {
		return nil
	}
	kind, value, found := strings.Cut(scope, ":")
	if !found || value == "" || len(value) > 128 || strings.TrimSpace(value) != value || strings.ContainsFunc(value, format.IsControl) || strings.ContainsFunc(value, format.IsBidiControl) {
		return fmt.Errorf("invalid standing-order scope %q", scope)
	}
	switch kind {
	case "role", "project":
		return nil
	case "session":
		if err := fsq.ValidateHandle(value); err != nil {
			return fmt.Errorf("invalid standing-order session %q", value)
		}
		return nil
	default:
		return fmt.Errorf("invalid standing-order scope %q", scope)
	}
}

func validateStandingOrderImportLinks(bundle ImportBundle) error {
	records := map[uint64]ImportRecord{}
	for _, record := range bundle.Records {
		if record.Kind == ImportKindStandingOrder {
			number, _ := importRecordNumber(record)
			records[number] = record
		}
	}
	successors := map[uint64]uint64{}
	predecessors := map[uint64]uint64{}
	for number, record := range records {
		if record.SuccessorLegacyID == "" {
			continue
		}
		successor, _ := standingOrderAliasNumber(record.SuccessorLegacyID)
		if _, found := records[successor]; !found {
			return fmt.Errorf("%s: successor %s must name a standing order in the same bundle", record.LegacyID, record.SuccessorLegacyID)
		}
		if previous, exists := predecessors[successor]; exists && previous != number {
			return fmt.Errorf("standing order S%d has multiple replaced predecessors", successor)
		}
		successors[number], predecessors[successor] = successor, number
	}
	for start := range successors {
		current, visited := start, map[uint64]bool{}
		for {
			next, found := successors[current]
			if !found {
				break
			}
			if visited[next] {
				return fmt.Errorf("standing order S%d has a replacement cycle", start)
			}
			visited[next], current = true, next
		}
	}
	return nil
}

func standingOrderImportPredecessors(bundle ImportBundle) map[uint64]uint64 {
	predecessors := map[uint64]uint64{}
	for _, record := range bundle.Records {
		if record.Kind != ImportKindStandingOrder || record.SuccessorLegacyID == "" {
			continue
		}
		number, _ := importRecordNumber(record)
		successor, _ := standingOrderAliasNumber(record.SuccessorLegacyID)
		predecessors[successor] = number
	}
	return predecessors
}

func standingOrderImportRecordByNumber(bundle ImportBundle, number uint64) ImportRecord {
	for _, record := range bundle.Records {
		if record.Kind == ImportKindStandingOrder {
			candidate, _ := importRecordNumber(record)
			if candidate == number {
				return record
			}
		}
	}
	return ImportRecord{}
}

func standingOrderImportMessageID(state standingOrderImportState, system string, record ImportRecord, role, importStamp string) string {
	if id := state.imported[importSuffix(system, record, role)]; id != "" {
		return id
	}
	return CanonicalImportID(system, record, role, importStamp)
}

func standingOrderImportMessages(bundle ImportBundle, record ImportRecord, predecessors map[uint64]uint64, state standingOrderImportState, importStamp time.Time) (format.Message, []byte, *format.Message, []byte, error) {
	context := map[string]any{StandingOrderImportContext: map[string]any{
		"source":        bundle.Source.System,
		"bundle_digest": importBundleDigest(bundle),
	}}
	if role, found := strings.CutPrefix(record.Scope, "role:"); found {
		context["order_audience_role"] = role
	} else if session, found := strings.CutPrefix(record.Scope, "session:"); found {
		context["order_audience_session"] = session
	}
	if len(context) == 0 {
		context = nil
	}
	id := standingOrderImportMessageID(state, bundle.Source.System, record, importRoleRecord, importStamp.UTC().Format(time.RFC3339Nano))
	created, err := time.Parse(time.RFC3339Nano, record.CreatedAt)
	if err != nil {
		return format.Message{}, nil, nil, nil, err
	}
	message := format.Message{Header: format.Header{
		Schema: format.CurrentSchema, ID: id, From: thread.HumanHandle, To: []string{thread.HumanHandle},
		Thread: "standing-orders", Created: created.UTC().Format(time.RFC3339Nano), Notify: format.NotifyPassive,
		Priority: format.PriorityNormal, Kind: format.KindDecision, Labels: []string{"standing-order"}, Context: context,
	}, Body: record.Words}
	number, _ := importRecordNumber(record)
	if predecessor, found := predecessors[number]; found {
		previous := standingOrderImportRecordByNumber(bundle, predecessor)
		if !standingOrderSourceOnly(previous) {
			message.Header.Refs = []string{standingOrderImportMessageID(state, bundle.Source.System, previous, importRoleRecord, importStamp.UTC().Format(time.RFC3339Nano))}
		}
	}
	data, err := message.Marshal()
	if err != nil {
		return format.Message{}, nil, nil, nil, err
	}
	if len(data) > format.MaxMessageSize {
		return format.Message{}, nil, nil, nil, fmt.Errorf("%s: imported message exceeds %d bytes", record.LegacyID, format.MaxMessageSize)
	}
	if record.State == "active" {
		return message, data, nil, nil, nil
	}
	// The withdrawal has no alias of its own. When the order's identity was
	// recovered from a surviving alias, the pruned withdrawal restores under
	// the same import timestamp; stored withdrawal evidence still wins above.
	withdrawalStamp := importStamp.UTC().Format(time.RFC3339Nano)
	if stamp, _, found := strings.Cut(id, "_import_"); found {
		if parsed, err := time.Parse(fsq.IDStampLayout, stamp); err == nil {
			withdrawalStamp = parsed.UTC().Format(time.RFC3339Nano)
		}
	}
	withdrawalID := standingOrderImportMessageID(state, bundle.Source.System, record, importRoleWithdrawal, withdrawalStamp)
	closed, err := time.Parse(time.RFC3339Nano, record.ClosedAt)
	if err != nil {
		return format.Message{}, nil, nil, nil, err
	}
	withdrawal := format.Message{Header: format.Header{
		Schema: format.CurrentSchema, ID: withdrawalID, From: thread.HumanHandle, To: []string{thread.HumanHandle},
		Thread: "standing-orders", Created: closed.UTC().Format(time.RFC3339Nano), Refs: []string{id}, Notify: format.NotifyPassive,
		Priority: format.PriorityNormal, Kind: format.KindDecision, Labels: []string{"standing-order-withdrawn"},
		Context: map[string]any{StandingOrderImportContext: context[StandingOrderImportContext]},
	}, Body: "Standing order withdrawn."}
	withdrawalData, err := withdrawal.Marshal()
	if err != nil {
		return format.Message{}, nil, nil, nil, err
	}
	if len(withdrawalData) > format.MaxMessageSize {
		return format.Message{}, nil, nil, nil, fmt.Errorf("%s: imported withdrawal exceeds %d bytes", record.LegacyID, format.MaxMessageSize)
	}
	return message, data, &withdrawal, withdrawalData, nil
}

func readStandingOrderImportState(root *fsq.DeliveryRoot) (standingOrderImportState, error) {
	state := standingOrderImportState{raw: map[string][]byte{}, withdrawalRaw: map[string][]byte{}, withdrawn: map[string]bool{}, freshHistory: map[string]bool{}, imported: map[string]string{}}
	dir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
	entries, err := root.ReadDir(dir)
	if err != nil {
		return state, err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		data, err := root.ReadRegularNoFollow(dir + "/" + entry.Name())
		if err != nil {
			return state, err
		}
		message, err := format.ParseMessage(data)
		if err != nil {
			return state, fmt.Errorf("parse standing-order import state %s: %w", dir+"/"+entry.Name(), err)
		}
		if message.Header.Thread != "standing-orders" || message.Header.From != thread.HumanHandle || message.Header.FromProject != "" || message.Header.Kind != format.KindDecision {
			continue
		}
		if message.Header.ID+".md" != entry.Name() {
			return state, fmt.Errorf("standing-order message ID changed while being read")
		}
		if _, suffix, found := strings.Cut(message.Header.ID, "_import_"); found {
			suffix = "_import_" + suffix
			if previous := state.imported[suffix]; previous != "" && previous != message.Header.ID {
				return state, fmt.Errorf("standing-order import identity %s has multiple timestamps", suffix)
			}
			state.imported[suffix] = message.Header.ID
		}
		if hasLabel(message.Header.Labels, "standing-order-withdrawn") {
			state.withdrawalRaw[message.Header.ID] = data
			state.freshHistory[message.Header.ID] = hasLabel(message.Header.Labels, standingOrderFreshHistoryLabel)
			for _, ref := range message.Header.Refs {
				state.withdrawn[ref] = true
				if _, suffix, found := strings.Cut(ref, "_import_"); found {
					suffix = "_import_" + suffix
					if previous := state.imported[suffix]; previous != "" && previous != ref {
						return state, fmt.Errorf("standing-order import identity %s has multiple timestamps", suffix)
					}
					// A withdrawal published before its order preserves the order's
					// identity for the resume that completes the pair.
					state.imported[suffix] = ref
				}
			}
			continue
		}
		if hasLabel(message.Header.Labels, "standing-order") {
			state.raw[message.Header.ID] = data
			for _, ref := range message.Header.Refs {
				if _, suffix, found := strings.Cut(ref, "_import_"); found {
					suffix = "_import_" + suffix
					if previous := state.imported[suffix]; previous != "" && previous != ref {
						return state, fmt.Errorf("standing-order import identity %s has multiple timestamps", suffix)
					}
					// A stored successor preserves its predecessor's identity for
					// the resume that completes the replacement pair.
					state.imported[suffix] = ref
				}
			}
		}
	}
	// An older board could prune imported evidence while keeping its aliases.
	// Reuse each surviving alias target so the replay restores the record
	// under its stable identity instead of minting a new timestamp. Stored
	// evidence above wins over an alias pointing at another timestamp.
	aliases, err := displayid.ImportedAliasTargets(root)
	if err != nil {
		return state, err
	}
	for suffix, target := range aliases {
		if state.imported[suffix] == "" {
			state.imported[suffix] = target.ID
		}
	}
	return state, nil
}

func hasLabel(labels []string, wanted string) bool {
	for _, label := range labels {
		if label == wanted {
			return true
		}
	}
	return false
}

func sameStandingOrderImportFacts(stored, expected []byte) bool {
	left, err := format.ParseMessage(stored)
	if err != nil {
		return false
	}
	right, err := format.ParseMessage(expected)
	if err != nil {
		return false
	}
	for _, message := range []*format.Message{&left, &right} {
		provenance, ok := message.Header.Context[StandingOrderImportContext].(map[string]any)
		if ok {
			// A later export has a new digest. The first imported digest remains
			// provenance; it is not a change to the order's source facts.
			delete(provenance, "bundle_digest")
		}
	}
	return reflect.DeepEqual(left, right)
}

// standingOrderImportBetweenWritesForTest stops a closed import between its
// two canonical writes. Production leaves it nil.
var standingOrderImportBetweenWritesForTest func() error

func commitStandingOrderImport(root *fsq.DeliveryRoot, plan ImportPlan) error {
	hasStandingOrders := false
	for _, record := range plan.Records {
		if record.record.Kind == ImportKindStandingOrder {
			hasStandingOrders = true
			break
		}
	}
	if !hasStandingOrders {
		return nil
	}
	state, err := readStandingOrderImportState(root)
	if err != nil {
		return err
	}
	aliases, err := displayid.ImportedAliasTargets(root)
	if err != nil {
		return err
	}
	for _, record := range plan.Records {
		if record.record.Kind != ImportKindStandingOrder || record.Disposition == "source_only" {
			continue
		}
		for _, role := range []string{importRoleRecord, importRoleWithdrawal} {
			id := record.message.Header.ID
			if role == importRoleWithdrawal {
				if record.withdrawal == nil {
					continue
				}
				id = record.withdrawal.Header.ID
			}
			if committed := state.imported[importSuffix(record.source.System, record.record, role)]; committed != "" && committed != id {
				return fmt.Errorf("%w: another import committed %s; rerun the same bundle", ErrImportConflict, record.LegacyID)
			}
		}
		// A stored record and its surviving alias must name one identity;
		// otherwise the replay would write a second timestamped copy.
		for _, target := range aliases {
			if displayid.SameImportSuffix(target.ID, record.message.Header.ID) && target.ID != record.message.Header.ID {
				return fmt.Errorf("%w: %s alias target changed during import", ErrImportConflict, record.LegacyID)
			}
		}
	}
	dir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
	for _, record := range plan.Records {
		if record.record.Kind != ImportKindStandingOrder {
			continue
		}
		id := record.message.Header.ID
		stored, exists := state.raw[id]
		if record.Disposition == "source_only" {
			if exists {
				return fmt.Errorf("%w: source-only %s already has a native order", ErrImportConflict, record.LegacyID)
			}
			continue
		}
		if exists && !sameStandingOrderImportFacts(stored, record.data) {
			return fmt.Errorf("%w: %s changed during import", ErrImportConflict, record.LegacyID)
		}
		if !plan.resumePending && record.record.State == "active" && state.withdrawn[id] {
			return fmt.Errorf("%w: %s is active in the bundle but withdrawn in the queue", ErrImportConflict, record.LegacyID)
		}
		if record.withdrawal != nil {
			withdrawalID := record.withdrawal.Header.ID
			withdrawalStored, withdrawalExists := state.withdrawalRaw[withdrawalID]
			if withdrawalExists && !sameStandingOrderImportFacts(withdrawalStored, record.withdrawalData) {
				return fmt.Errorf("%w: %s withdrawal changed during import", ErrImportConflict, record.LegacyID)
			}
			if !withdrawalExists {
				if err := writeStandingOrderImportMessage(root, dir, withdrawalID, record.withdrawalData); err != nil {
					return err
				}
			}
		}
		// A closed pair publishes its withdrawal first. A crash can leave an
		// unresolved withdrawal, never an active order awaiting withdrawal.
		if standingOrderImportBetweenWritesForTest != nil && !exists && record.withdrawal != nil {
			if err := standingOrderImportBetweenWritesForTest(); err != nil {
				return err
			}
		}
		if !exists {
			if err := writeStandingOrderImportMessage(root, dir, record.message.Header.ID, record.data); err != nil {
				return err
			}
		}
	}
	return nil
}

func writeStandingOrderImportMessage(root *fsq.DeliveryRoot, dir, id string, data []byte) error {
	if err := root.WriteFileWholeExclusive(dir, id+".md", data, 0o600); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("commit imported standing order %s: %w", id, err)
		}
		stored, readErr := root.ReadRegularNoFollow(dir + "/" + id + ".md")
		if readErr != nil {
			return readErr
		}
		if !bytes.Equal(stored, data) {
			return fmt.Errorf("%w: standing order %s changed during import", ErrImportConflict, id)
		}
	}
	return nil
}

func standingOrderSourceOnly(record ImportRecord) bool {
	return record.Gate != "" || strings.HasPrefix(record.Scope, "project:")
}

func planStandingOrderImportRecord(bundle ImportBundle, record ImportRecord, state standingOrderImportState, predecessors map[uint64]uint64, reservedStamp, writeStamp time.Time, resumePending bool) (ImportPlanRecord, error) {
	planned := ImportPlanRecord{LegacyID: record.LegacyID, RecordKind: record.RecordKind, State: record.State,
		Words: record.Words, Scope: record.Scope, source: bundle.Source, record: record,
		noticeStamp: writeStamp.UTC().Format(fsq.IDStampLayout)}
	if standingOrderSourceOnly(record) {
		id := CanonicalImportID(bundle.Source.System, record, importRoleRecord, record.CreatedAt)
		if imported := state.imported[importSuffix(bundle.Source.System, record, importRoleRecord)]; imported != "" {
			id = imported
		}
		if _, exists := state.raw[id]; exists {
			return ImportPlanRecord{}, fmt.Errorf("%w: source-only %s already has a native order", ErrImportConflict, record.LegacyID)
		}
		planned.Disposition = "source_only"
		return planned, nil
	}
	planned.Disposition = "history"
	if record.State == "active" {
		planned.Disposition = "active"
	}
	message, data, withdrawal, withdrawalData, err := standingOrderImportMessages(bundle, record, predecessors, state, writeStamp)
	if err != nil {
		return ImportPlanRecord{}, err
	}
	planned.message, planned.data = message, data
	planned.CanonicalID = message.Header.ID
	stored, exists := state.raw[message.Header.ID]
	if exists && !sameStandingOrderImportFacts(stored, data) {
		return ImportPlanRecord{}, fmt.Errorf("%w: %s already has different stored facts", ErrImportConflict, record.LegacyID)
	}
	withdrawn := state.withdrawn[message.Header.ID]
	if !resumePending && record.State == "active" && withdrawn {
		return ImportPlanRecord{}, fmt.Errorf("%w: %s is active in the bundle but withdrawn in the queue", ErrImportConflict, record.LegacyID)
	}
	planned.Write = !exists
	freshHistory := false
	if withdrawal != nil {
		withdrawalStored, withdrawalExists := state.withdrawalRaw[withdrawal.Header.ID]
		freshHistory = !exists
		if withdrawalExists {
			freshHistory = state.freshHistory[withdrawal.Header.ID]
		} else if exists {
			orderStamp, _, _ := strings.Cut(message.Header.ID, "_import_")
			orderTime, err := time.Parse(fsq.IDStampLayout, orderStamp)
			if err != nil {
				return ImportPlanRecord{}, err
			}
			freshHistory = !orderTime.Before(reservedStamp.Truncate(time.Millisecond))
		}
		if freshHistory {
			withdrawal.Header.Labels = append(withdrawal.Header.Labels, standingOrderFreshHistoryLabel)
			withdrawalData, err = withdrawal.Marshal()
			if err != nil {
				return ImportPlanRecord{}, err
			}
			if len(withdrawalData) > format.MaxMessageSize {
				return ImportPlanRecord{}, fmt.Errorf("%s: imported withdrawal exceeds %d bytes", record.LegacyID, format.MaxMessageSize)
			}
		}
		planned.withdrawal, planned.withdrawalData = withdrawal, withdrawalData
		planned.WithdrawalID = withdrawal.Header.ID
		if withdrawalExists && !sameStandingOrderImportFacts(withdrawalStored, withdrawalData) {
			return ImportPlanRecord{}, fmt.Errorf("%w: %s withdrawal already has different stored facts", ErrImportConflict, record.LegacyID)
		}
		planned.Write = planned.Write || !withdrawalExists
	}
	if record.State == "active" && !withdrawn {
		planned.noticeAction = "add"
	} else if record.State != "active" && exists && withdrawal != nil && !freshHistory {
		planned.noticeAction = "withdraw"
	}
	return planned, nil
}
