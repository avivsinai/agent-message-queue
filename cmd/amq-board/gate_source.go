package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gateconfig"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

// gateApprovalHandle owns one already-open approval-state capability. Nothing in it
// comes from an owner-action POST.
type gateApprovalHandle struct {
	store  *actiongate.Store
	rootID string
	close  func() error
}

// openGateApproval opens exactly the enumerated queue/native source. A caller
// with a non-empty root ID must recheck that the directory is the same tree.
func openGateApproval(route board.ToolApprovalRoute) (gateApprovalHandle, error) {
	var root *fsq.DeliveryRoot
	var err error
	if route.Scope == (actiongate.RootScope{}) {
		root, err = gateconfig.OpenNativeRoot(route.Path)
	} else {
		identity, snapshotErr := fsq.SnapshotDeliveryRoot(route.Path)
		err = snapshotErr
		if err == nil {
			root, err = fsq.OpenDeliveryRoot(route.Path, identity)
		}
	}
	if err != nil {
		return gateApprovalHandle{}, err
	}
	closeRoot := func() error { return root.Close() }
	actual, err := fsq.StableTreeIdentityInfo(root.FileInfo())
	if err != nil || route.RootID != "" && actual != route.RootID {
		_ = closeRoot()
		if err == nil {
			err = fmt.Errorf("approval root was replaced")
		}
		return gateApprovalHandle{}, err
	}
	return gateApprovalHandle{store: actiongate.NewStore(root, route.Scope), rootID: actual, close: closeRoot}, nil
}

// nativeGateBinding is the authenticated native identity needed to admit a
// zero-scope request. An AMQ home or a claimed queue handle is not membership.
type nativeGateBinding struct {
	name, harness, session string
	queueSession           string
	rootID                 string
	target                 string
	incarnation            string
}

func nativeGateBindings(baseRoot string, queueRoots []board.ToolApprovalQueueRoot) ([]nativeGateBinding, error) {
	allowedRoots := make(map[string]string, len(queueRoots)+1)
	identity, err := fsq.StableTreeIdentity(baseRoot)
	if err != nil {
		return nil, err
	}
	allowedRoots[identity] = ""
	for _, source := range queueRoots {
		identity, err := fsq.StableTreeIdentity(source.Path)
		if err != nil {
			return nil, err
		}
		allowedRoots[identity] = source.Scope.QueueSession
	}
	available, err := binding.List()
	if err != nil {
		return nil, err
	}
	out := make([]nativeGateBinding, 0, len(available))
	for _, bound := range available {
		proof, fresh, err := dialog.ReadBoardBinding(bound.Name)
		if err != nil {
			continue
		}
		bound = fresh
		if bound.Carrier != "" && bound.Carrier != binding.CarrierNative || bound.Removed != "" {
			continue
		}
		queueSession, member := allowedRoots[proof.RootID]
		if !member {
			continue
		}
		if bound.Name != "" && bound.Harness != "" && bound.NativeSession != "" {
			out = append(out, nativeGateBinding{name: bound.Name, harness: bound.Harness, session: bound.NativeSession, queueSession: queueSession, rootID: proof.RootID, target: proof.Target, incarnation: proof.Incarnation})
		}
	}
	return out, nil
}

// gateApprovals attaches learned permissions and is the acquisition/owner-action
// adapter for tool approvals. It reads every selected root with the action-gate
// reader, applies exact membership proof,
// and carries only the authenticated source route beside private tool IDs.
func gateApprovals(ctx context.Context, m *board.Model, now time.Time) error {
	board.AttachToolPermissions(m)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	roots, err := board.ToolApprovalQueueRoots(m)
	if err != nil {
		set := board.ReadToolApprovals(nil, now)
		board.AttachToolApprovals(m, set)
		return err
	}
	native, err := nativeGateBindings(m.BaseRoot, roots)
	if err != nil {
		set := board.ReadToolApprovals(nil, now)
		board.AttachToolApprovals(m, set)
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		set := board.ReadToolApprovals(nil, now)
		board.AttachToolApprovals(m, set)
		return err
	}
	var records []actiongate.Request
	routes := make(map[string]board.ToolApprovalRoute)
	duplicates := make(map[string]bool)
	outside := 0
	read := func(route board.ToolApprovalRoute, admit func(actiongate.Request) bool) error {
		handle, err := openGateApproval(route)
		if err != nil {
			return err
		}
		defer func() { _ = handle.close() }()
		route.RootID = handle.rootID
		rows, err := handle.store.List(now)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if !admit(row) {
				outside++
				continue
			}
			trackGateApprovalRoute(routes, duplicates, row, route)
			records = append(records, row)
		}
		return nil
	}
	for _, source := range roots {
		route := board.ToolApprovalRoute{Path: source.Path, Scope: source.Scope}
		if err := read(route, func(record actiongate.Request) bool {
			shown, _ := board.AdmittedQueueToolApprovals([]actiongate.Request{record}, source)
			return len(shown) == 1
		}); err != nil {
			set := board.ReadToolApprovals(nil, now)
			board.AttachToolApprovals(m, set)
			return err
		}
	}
	nativeRoot := board.ToolApprovalRoute{Path: amqhome.Under(home)}
	if err := read(nativeRoot, func(record actiongate.Request) bool {
		if record.Actor != actiongate.NativeActor || record.BaseRoot != "" || record.QueueSession != "" {
			return false
		}
		for _, bound := range native {
			if bound.name == record.DialogBinding && bound.harness == record.Harness && bound.session == record.HarnessSession {
				return true
			}
		}
		return false
	}); err != nil && !os.IsNotExist(err) {
		set := board.ReadToolApprovals(nil, now)
		board.AttachToolApprovals(m, set)
		return err
	}
	set := board.ReadToolApprovals(func(time.Time) ([]board.ToolApproval, error) {
		return board.CanonicalToolApprovals(records), nil
	}, now)
	set.OutsideBoard = outside
	for i := range set.Records {
		if route, ok := routes[set.Records[i].ID]; ok {
			value := route
			set.Records[i].Route = &value
		}
	}
	board.AttachToolApprovals(m, set)
	bindGateApprovalRoutes(m, routes)
	return nil
}

func trackGateApprovalRoute(routes map[string]board.ToolApprovalRoute, duplicates map[string]bool, row actiongate.Request, route board.ToolApprovalRoute) {
	// Read-only board history supports an exact receipt retry too. It never
	// supplies approval; the store rechecks the proof and exact operation.
	if row.Status != actiongate.Pending && row.Status != actiongate.Approved && row.Status != actiongate.Denied {
		return
	}
	if _, found := routes[row.ID]; found {
		delete(routes, row.ID)
		duplicates[row.ID] = true
	} else if !duplicates[row.ID] {
		routes[row.ID] = route
	}
}

func bindGateApprovalRoutes(m *board.Model, routes map[string]board.ToolApprovalRoute) {
	for i := range m.Inbox.Items {
		approval := m.Inbox.Items[i].ToolApproval
		if approval == nil {
			continue
		}
		if route, ok := routes[approval.ID]; ok {
			value := route
			approval.Route = &value
		}
		if approval.Source != "queue" && approval.Source != "native" {
			approval.Route = nil
		}
	}
}
