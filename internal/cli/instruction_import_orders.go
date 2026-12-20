package cli

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/route"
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

func planStandingOrderNotices(rootPath string, plan instruction.ImportPlan, bundle instruction.ImportBundle) ([]standingOrderNotice, error) {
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
		createdAt := sourceRecord.CreatedAt
		subject, body, refs, role := "Standing order", sourceRecord.Words, []string(nil), "add"
		if predecessor := predecessorIDs[record.LegacyID]; predecessor != "" {
			refs = []string{predecessor}
		}
		if action == "withdraw" {
			createdAt = sourceRecord.ClosedAt
			subject = "Standing order withdrawn"
			body = "Standing order withdrawn.\n\n" + sourceRecord.Words
			refs = []string{record.CanonicalID}
			role = "withdraw"
		}
		for _, target := range targets {
			id := instruction.CanonicalImportID(bundle.Source.System, sourceRecord, "notice/"+role+"/"+target.session+"/"+target.handle, record.NoticeTimestamp().Format(time.RFC3339Nano))
			created, err := time.Parse(time.RFC3339Nano, createdAt)
			if err != nil {
				return nil, err
			}
			message := format.Message{Header: format.Header{
				Schema: format.CurrentSchema, ID: id, From: thread.HumanHandle, To: []string{target.handle},
				Thread: "standing-orders", Subject: subject, Created: created.UTC().Format(time.RFC3339Nano), Refs: refs,
				Notify: format.NotifyPassive, Priority: format.PriorityLow, Kind: format.KindStatus,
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

func readStandingOrderImportRoster(base string) ([]standingOrderRosterSeat, error) {
	type scope struct{ root, session string }
	scopes := []scope{{root: base}}
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() || !isCanonicalSessionName(entry.Name()) {
			continue
		}
		path := filepath.Join(base, entry.Name())
		if err := route.ValidateSessionRoot(path); err != nil {
			continue
		}
		scopes = append(scopes, scope{root: path, session: entry.Name()})
	}
	seen := map[string]bool{}
	var seats []standingOrderRosterSeat
	for _, scope := range scopes {
		handles, err := standingOrderImportAgentHandles(scope.root)
		if err != nil {
			return nil, err
		}
		for _, handle := range handles {
			if handle == thread.HumanHandle {
				continue
			}
			key := scope.session + "\x00" + handle
			if seen[key] {
				continue
			}
			seen[key] = true
			role := ""
			identity, err := agentidentity.Read(scope.root, handle)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			if err == nil && identity.Launch != nil {
				role = identity.Launch.Role
			}
			seats = append(seats, standingOrderRosterSeat{session: scope.session, handle: handle, role: role})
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

func standingOrderImportAgentHandles(root string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(root, "agents"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	handles := []string{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if err := fsq.ValidateHandle(entry.Name()); err != nil {
			return nil, err
		}
		handles = append(handles, entry.Name())
	}
	slices.Sort(handles)
	return handles, nil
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

func deliverStandingOrderNotices(rootPath string, plan instruction.ImportPlan, bundle instruction.ImportBundle, action string) error {
	notices, err := planStandingOrderNotices(rootPath, plan, bundle)
	if err != nil {
		return err
	}
	for _, notice := range notices {
		if notice.action != action {
			continue
		}
		committed, err := standingOrderNoticeCommitted(rootPath, notice)
		if err != nil {
			return err
		}
		if committed {
			continue
		}
		if err := sendStandingOrderNotice(rootPath, notice); err != nil {
			committed, checkErr := standingOrderNoticeCommitted(rootPath, notice)
			if checkErr != nil {
				return errors.Join(err, checkErr)
			}
			if !committed {
				return err
			}
		}
	}
	return nil
}

func standingOrderNoticeCommitted(base string, notice standingOrderNotice) (bool, error) {
	source, err := openStandingOrderImportRoot(base)
	if err != nil {
		return false, err
	}
	defer func() { _ = source.Close() }()
	outbox := filepath.Join("agents", thread.HumanHandle, "outbox", "sent", notice.message.Header.ID+".md")
	found, err := standingOrderNoticeCopyMatches(source, outbox, notice.data)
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
		path := filepath.Join("agents", notice.recipient, "inbox", leaf, notice.message.Header.ID+".md")
		found, err := standingOrderNoticeCopyMatches(target, path, notice.data)
		if err != nil {
			return false, err
		}
		if found {
			if err := source.WriteFileWholeExclusive(filepath.Dir(outbox), filepath.Base(outbox), notice.data, 0o600); err != nil {
				if !errors.Is(err, os.ErrExist) {
					return false, err
				}
				return standingOrderNoticeCopyMatches(source, outbox, notice.data)
			}
			return true, nil
		}
	}
	return false, nil
}

func standingOrderNoticeCopyMatches(root *fsq.DeliveryRoot, path string, expected []byte) (bool, error) {
	data, err := root.ReadRegularNoFollow(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !bytes.Equal(data, expected) {
		return false, fmt.Errorf("%w: notice %s has different stored facts", instruction.ErrImportConflict, strings.TrimSuffix(filepath.Base(path), ".md"))
	}
	return true, nil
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
