package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type standingOrderNotice struct {
	recordIndex int
	action      string
	session     string
	recipient   string
	message     format.Message
	data        []byte
}

type standingOrderRosterSeat struct {
	session string
	handle  string
	role    string
}

func standingOrderNotices(rootPath string, plan instruction.ImportPlan, bundle instruction.ImportBundle) ([]standingOrderNotice, error) {
	needed := false
	for _, record := range plan.Records {
		needed = needed || record.NoticeAction() != ""
	}
	if !needed {
		return nil, nil
	}
	roster, err := readStandingOrderImportRoster(rootPath)
	if err != nil {
		return nil, err
	}
	sourceRecords := map[string]instruction.ImportRecord{}
	canonicalIDs := map[string]string{}
	for _, record := range plan.Records {
		canonicalIDs[record.LegacyID] = record.CanonicalID
	}
	predecessorIDs := map[string]string{}
	for _, record := range bundle.Records {
		if record.Kind == instruction.ImportKindStandingOrder {
			sourceRecords[record.LegacyID] = record
			if record.SuccessorLegacyID != "" {
				predecessorIDs[record.SuccessorLegacyID] = canonicalIDs[record.LegacyID]
			}
		}
	}
	var notices []standingOrderNotice
	for index, record := range plan.Records {
		action := record.NoticeAction()
		if action == "" {
			continue
		}
		sourceRecord, found := sourceRecords[record.LegacyID]
		if !found {
			return nil, fmt.Errorf("standing-order plan %s has no source record", record.LegacyID)
		}
		targets := standingOrderNoticeTargets(roster, record.Scope)
		noticeAt, err := record.NoticeTimestamp()
		if err != nil {
			return nil, err
		}
		historicalKey, historicalAt := "order_created_at", sourceRecord.CreatedAt
		subject, body, refs, role := "Standing order", sourceRecord.Words, []string(nil), "add"
		labels := []string{"standing-order"}
		if predecessor := predecessorIDs[record.LegacyID]; predecessor != "" {
			refs = []string{predecessor}
		}
		if action == "withdraw" {
			historicalKey, historicalAt = "order_closed_at", sourceRecord.ClosedAt
			subject = "Standing order withdrawn"
			body = "Standing order withdrawn.\n\n" + sourceRecord.Words
			refs = []string{record.CanonicalID}
			role = "withdraw"
			labels = []string{"standing-order-withdrawn"}
		}
		for _, target := range targets {
			id := instruction.CanonicalImportID(bundle.Source.System, sourceRecord, "notice/"+role+"/"+target.session+"/"+target.handle, noticeAt.Format(time.RFC3339Nano))
			message := format.Message{Header: format.Header{
				Schema: format.CurrentSchema, ID: id, From: thread.HumanHandle, To: []string{target.handle},
				Thread: "standing-orders", Subject: subject, Created: noticeAt.UTC().Format(time.RFC3339Nano), Refs: refs,
				Notify: format.NotifyPassive, Priority: format.PriorityLow, Kind: format.KindStatus, Labels: labels,
				Context: map[string]any{historicalKey: historicalAt},
			}, Body: body}
			data, err := message.Marshal()
			if err != nil {
				return nil, err
			}
			notices = append(notices, standingOrderNotice{recordIndex: index, action: action, session: target.session,
				recipient: target.handle, message: message, data: data})
		}
	}
	return notices, nil
}

func planStandingOrderNotices(rootPath string, plan instruction.ImportPlan, bundle instruction.ImportBundle) ([]standingOrderNotice, error) {
	notices, err := standingOrderNotices(rootPath, plan, bundle)
	if err != nil {
		return nil, err
	}
	pending := notices[:0]
	for _, notice := range notices {
		committed, err := standingOrderNoticeCommitted(rootPath, notice)
		if err != nil {
			return nil, err
		}
		if !committed {
			pending = append(pending, notice)
		}
	}
	return pending, nil
}

func readStandingOrderImportRoster(base string) ([]standingOrderRosterSeat, error) {
	scopes, err := inventoryProject(base, true)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var seats []standingOrderRosterSeat
	for _, scope := range scopes {
		if scope.Err != nil {
			return nil, scope.Err
		}
		for _, agent := range opsAgentRows(scope.Root, scope) {
			handle := agent.Handle
			if handle == thread.HumanHandle {
				continue
			}
			key := scope.Session + "\x00" + handle
			if seen[key] {
				continue
			}
			seen[key] = true
			role := ""
			identity, err := agentidentity.Read(scope.Root, handle)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			if err == nil && identity.Launch != nil {
				role = identity.Launch.Role
			}
			seats = append(seats, standingOrderRosterSeat{session: scope.Session, handle: handle, role: role})
		}
	}
	slices.SortFunc(seats, func(a, b standingOrderRosterSeat) int {
		if a.session != b.session {
			return strings.Compare(a.session, b.session)
		}
		return strings.Compare(a.handle, b.handle)
	})
	return seats, nil
}

func standingOrderNoticeTargets(roster []standingOrderRosterSeat, scope string) []standingOrderRosterSeat {
	kind, value, _ := strings.Cut(scope, ":")
	var targets []standingOrderRosterSeat
	for _, seat := range roster {
		if scope != "all" && ((kind == "role" && seat.role != value) || (kind == "session" && seat.session != value)) {
			continue
		}
		targets = append(targets, seat)
	}
	return targets
}

func deliverStandingOrderNotices(rootPath string, plan instruction.ImportPlan, bundle instruction.ImportBundle, action string) (int, error) {
	notices, err := standingOrderNotices(rootPath, plan, bundle)
	if err != nil {
		return 0, err
	}
	sent := 0
	for _, notice := range notices {
		if notice.action != action {
			continue
		}
		committed, err := standingOrderNoticeCommitted(rootPath, notice)
		if err != nil {
			return sent, err
		}
		if committed {
			if err := repairStandingOrderNoticeOutbox(rootPath, notice); err != nil {
				return sent, err
			}
			continue
		}
		if err := sendStandingOrderNotice(rootPath, notice); err != nil {
			committed, checkErr := standingOrderNoticeCommitted(rootPath, notice)
			if checkErr != nil {
				return sent, errors.Join(err, checkErr)
			}
			if !committed {
				return sent, err
			}
			if repairErr := repairStandingOrderNoticeOutbox(rootPath, notice); repairErr != nil {
				return sent, repairErr
			}
			continue
		}
		plan.Records[notice.recordIndex].NoticeCount++
		sent++
	}
	return sent, nil
}

func standingOrderNoticeCommitted(base string, notice standingOrderNotice) (bool, error) {
	source, err := openStandingOrderImportRoot(base)
	if err != nil {
		return false, err
	}
	defer func() { _ = source.Close() }()
	outbox := filepath.Join("agents", thread.HumanHandle, "outbox", "sent")
	_, _, found, err := standingOrderNoticeCopy(source, outbox, notice.message)
	if err != nil || found {
		return found, err
	}
	targetPath := base
	if notice.session != "" {
		targetPath = filepath.Join(base, notice.session)
	}
	target, err := openStandingOrderImportRoot(targetPath)
	if err != nil {
		return false, err
	}
	defer func() { _ = target.Close() }()
	for _, leaf := range []string{"new", "cur"} {
		dir := filepath.Join("agents", notice.recipient, "inbox", leaf)
		_, _, found, err := standingOrderNoticeCopy(target, dir, notice.message)
		if err != nil || found {
			return found, err
		}
	}
	return false, nil
}

func repairStandingOrderNoticeOutbox(base string, notice standingOrderNotice) error {
	source, err := openStandingOrderImportRoot(base)
	if err != nil {
		return err
	}
	defer func() { _ = source.Close() }()
	outbox := filepath.Join("agents", thread.HumanHandle, "outbox", "sent")
	_, _, found, err := standingOrderNoticeCopy(source, outbox, notice.message)
	if err != nil || found {
		return err
	}
	if err := source.WriteFileWholeExclusive(outbox, notice.message.Header.ID+".md", notice.data, 0o600); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	_, _, found, err = standingOrderNoticeCopy(source, outbox, notice.message)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("committed notice %s has no owner-outbox copy after repair", notice.message.Header.ID)
	}
	return nil
}

func standingOrderNoticeCopy(root *fsq.DeliveryRoot, dir string, expected format.Message) (format.Message, []byte, bool, error) {
	entries, err := root.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return format.Message{}, nil, false, nil
	}
	if err != nil {
		return format.Message{}, nil, false, err
	}
	_, suffix, found := strings.Cut(expected.Header.ID, "_import_")
	if !found {
		return format.Message{}, nil, false, fmt.Errorf("notice %s has no import identity", expected.Header.ID)
	}
	suffix = "_import_" + suffix + ".md"
	var stored format.Message
	var storedData []byte
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), suffix) {
			continue
		}
		if storedData != nil {
			return format.Message{}, nil, false, fmt.Errorf("%w: multiple notices share %s", instruction.ErrImportConflict, strings.TrimSuffix(suffix, ".md"))
		}
		data, err := root.ReadRegularNoFollow(filepath.Join(dir, entry.Name()))
		if err != nil {
			return format.Message{}, nil, false, err
		}
		stored, err = format.ParseMessage(data)
		if err != nil {
			return format.Message{}, nil, false, err
		}
		if stored.Header.ID+".md" != entry.Name() {
			return format.Message{}, nil, false, fmt.Errorf("notice ID changed while being read")
		}
		if !sameStandingOrderNoticeFacts(stored, expected) {
			return format.Message{}, nil, false, fmt.Errorf("%w: notice %s has different stored facts", instruction.ErrImportConflict, stored.Header.ID)
		}
		storedData = data
	}
	return stored, storedData, storedData != nil, nil
}

func sameStandingOrderNoticeFacts(stored, expected format.Message) bool {
	data, err := expected.Marshal()
	if err != nil {
		return false
	}
	expected, err = format.ParseMessage(data)
	if err != nil {
		return false
	}
	stored.Header.ID, expected.Header.ID = "", ""
	stored.Header.Created, expected.Header.Created = "", ""
	return reflect.DeepEqual(stored, expected)
}

func sendStandingOrderNotice(base string, notice standingOrderNotice) error {
	args := []string{"--root", base, "--me", thread.HumanHandle, "--to", notice.recipient,
		"--notify", format.NotifyPassive, "--priority", format.PriorityLow, "--kind", format.KindStatus,
		"--thread", "standing-orders", "--subject", notice.message.Header.Subject}
	if notice.session != "" {
		args = append(args, "--session", notice.session)
	}
	if len(notice.message.Header.Refs) != 0 {
		args = append(args, "--refs", strings.Join(notice.message.Header.Refs, ","))
	}
	created, err := time.Parse(time.RFC3339Nano, notice.message.Header.Created)
	if err != nil {
		return err
	}
	return planSendStep(args, nil, false, true, base, func(m outgoingMessage) error {
		return withOutgoingAdmission(m, func(m outgoingMessage) error {
			m.body = notice.message.Body
			m.labels = slices.Clone(notice.message.Header.Labels)
			m.context = notice.message.Header.Context
			m.importID = notice.message.Header.ID
			m.importCreated = created
			m.silent = true
			out, err := sendOutgoingAuthorized(m)
			if err != nil {
				return err
			}
			return out.OutboxErr
		})
	})
}

func openStandingOrderImportRoot(path string) (*fsq.DeliveryRoot, error) {
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		return nil, err
	}
	return fsq.OpenDeliveryRoot(path, identity)
}
