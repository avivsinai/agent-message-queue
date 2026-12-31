package launch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

const (
	rebootResumeRemedy                    = "Run amq launch resume --all to restore eligible sessions after a reboot."
	RebootReasonPresentLayoutSeatRecovery = "present_layout_seat_recovery"
	RebootReasonSeatRecoveryUnavailable   = "seat_recovery_unavailable"
	RebootReasonMixedBootStaleSeats       = "mixed_boot_stale_seats"
)

var ErrRecoveryBindingChanged = errors.New("recovery binding generation changed")

type RebootState struct {
	Status     string `json:"status"`
	Reason     string `json:"reason"`
	Generation string `json:"generation,omitempty"`
	Remedy     string `json:"remedy,omitempty"`
}

// SeatRecoveryUnavailableRemedy names the whole-team route when one-seat
// recovery has no safe candidate.
func SeatRecoveryUnavailableRemedy(session string) string {
	return fmt.Sprintf("AMQ cannot bring back only the ended seat here; exit the other seats of the team and close their terminals, then from a terminal outside the team run amq launch close --session %s, then amq launch --session %s --resume-only to bring the whole team back", shellQuote(session), shellQuote(session))
}

// RebootInspectOptions controls explicit recovery after same-boot terminal loss.
type RebootInspectOptions struct {
	AllowSameBoot  bool
	PlannedHandles []string
}

func InspectReboot(root *fsq.DeliveryRoot, host string, backends map[string]Backend) RebootState {
	return InspectRebootWithOptions(root, host, backends, RebootInspectOptions{})
}

func rebootInspectRemedy(root *fsq.DeliveryRoot) string {
	return "Inspect the session, then run amq launch --session " + filepath.Base(root.Base()) + " --resume-only from its project."
}

func InspectRebootWithOptions(root *fsq.DeliveryRoot, host string, backends map[string]Backend, options RebootInspectOptions) RebootState {
	refuse := func(reason string) RebootState {
		return RebootState{Status: "action_required", Reason: reason, Remedy: rebootInspectRemedy(root)}
	}
	if _, present, err := loadOptionalJournal(root); err != nil || present {
		return refuse("launch_journal_unresolved")
	}
	b, err := LoadBinding(root)
	if errors.Is(err, os.ErrNotExist) {
		return RebootState{Status: "skipped", Reason: "no_binding"}
	}
	if err != nil {
		return refuse("binding_unreadable")
	}
	if host == "" {
		return refuse("host_unverified")
	}
	if here := currentHostIdentity(host); compareHostIdentity(b.HostIdentity, here) != identityMatch {
		// The launcher is not probed: session list comes here for every session.
		return RebootState{Status: "skipped", Reason: "foreign_host", Remedy: foreignBindingRemedy(filepath.Base(root.Base()), b, here, "", b.Backend, false) +
			" (if " + b.Backend + " does not run on this host, name a --launcher that does)"}
	}
	if b.BootID == "" {
		return refuse("binding_boot_id_missing")
	}
	if b.Backend == LauncherTMux {
		if pendingHandle, pendingErr := unresolvedFreshSeatReplace(root, b, ""); pendingErr != nil {
			return refuse("ticket_unverified")
		} else if pendingHandle != "" {
			return refuse("seat_replace_unresolved")
		}
	}
	holder, err := currentHolder()
	if err != nil || holder.BootID == "" {
		return refuse("host_boot_id_unavailable")
	}
	boot := CompareBootID(b.BootID, holder.BootID)
	if boot == BootIDUnknown {
		return refuse("boot_identity_uncertain")
	}
	backend := backends[b.Backend]
	if backend == nil {
		return refuse("backend_unavailable")
	}
	// A team recorded in another container is resumed under the same limits as
	// one recorded before a reboot.
	team := inspectTeamEnd(root, &b, false, options.PlannedHandles...)
	sameBoot := !team.elsewhere
	dir, dirErr := closeStateDir(root)
	if dirErr != nil {
		return refuse("close_record_unreadable")
	}
	closed, closeErr := readLastClose(dir)
	_ = dir.Close()
	if closeErr != nil && !errors.Is(closeErr, os.ErrNotExist) {
		return refuse("close_record_unreadable")
	}
	if closeErr == nil && closed.Generation != "" && closed.Generation == b.EffectiveGeneration() {
		return RebootState{Status: "skipped", Reason: "closed_generation", Generation: b.EffectiveGeneration()}
	}
	if team.elsewhere {
		switch backend.(type) {
		case *RexBackend:
			return refuse("rex_restored_panes_require_inspection")
		case *TmuxBackend:
			if _, _, err := parseTmuxSessionResource(b); err != nil {
				return refuse("tmux_parent_placement_requires_operator")
			}
		}
	}
	// A present intact layout needs no new terminal. InspectAbsent alone can
	// mean that a parent disappeared while a leaf survives in another window.
	if ghostty, ok := backend.(*GhosttyBackend); ok {
		// The app-generation probe addresses the process list without opening Ghostty.
		ctx, cancel := context.WithTimeout(context.Background(), backendCommandTimeout)
		defer cancel()
		if _, err := ghostty.run(ctx, "app-generation"); err != nil {
			state := refuse("backend_unavailable")
			state.Remedy = "Open Ghostty, then run the same command again."
			return state
		}
	}
	inspected, err := backend.Inspect(InspectRequest{Root: root, Binding: b})
	if boot == BootIDMismatch && b.Backend == LauncherGhostty && err == nil &&
		(inspected.Status == InspectPresent && !inspected.ActionRequired || inspected.Status == InspectUnknown && len(inspected.MissingSeats) > 0) {
		offer, reason, handle := previousBootGhosttySeatRecovery(root, b)
		if reason != "" {
			state := refuse(reason)
			switch reason {
			case RebootReasonMixedBootStaleSeats:
				state.Remedy = "Seat " + handle + " exited on a different boot than the binding. Running amq launch --session " + filepath.Base(root.Base()) + " --resume-only from its project will restart stale seats from both boots; use it only if that is intended."
			case RebootReasonSeatRecoveryUnavailable:
				state.Remedy = "Seat " + handle + " has no usable previous-boot recovery evidence. Retry first if the holder check was transient. Otherwise exit the seats, run amq launch close --session " + filepath.Base(root.Base()) + " from the project, then launch again with recover_exited_seats enabled. The refusal repeats until that relaunch."
			}
			return state
		}
		if offer {
			return RebootState{Status: "eligible", Reason: RebootReasonPresentLayoutSeatRecovery, Generation: b.EffectiveGeneration(), Remedy: rebootResumeRemedy}
		}
	}
	if err == nil && !inspected.ActionRequired && inspected.Status == InspectPresent {
		return RebootState{Status: "skipped", Reason: "layout_present"}
	}
	if err != nil || inspected.ActionRequired || inspected.Status != InspectAbsent {
		return refuse("layout_inspect_unknown")
	}
	inventory, ok := backend.(interface {
		VerifyTerminalsAbsent(context.Context, BindingRecord) error
	})
	if !ok {
		return refuse("inventory_unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), backendCommandTimeout)
	defer cancel()
	if err := inventory.VerifyTerminalsAbsent(ctx, b); err != nil {
		state := refuse("terminal_absence_unverified")
		state.Remedy = err.Error() + ". " + state.Remedy
		return state
	}
	if sameBoot {
		switch backend.(type) {
		case *RexBackend:
			return refuse("rex_restored_panes_require_inspection")
		case *TmuxBackend:
			if _, _, err := parseTmuxSessionResource(b); err != nil {
				return refuse("tmux_parent_placement_requires_operator")
			}
		}
	}
	handles := map[string]bool{}
	boundHandles := map[string]bool{}
	seatHandles := bindingAgentHandles(b)
	for _, handle := range seatHandles {
		handles[handle] = true
		boundHandles[handle] = true
	}
	for _, handle := range options.PlannedHandles {
		if !handles[handle] {
			handles[handle] = true
			seatHandles = append(seatHandles, handle)
		}
	}
	if sameBoot {
		for _, handle := range seatHandles {
			ticket, ticketErr := LoadExecutionTicket(root, handle)
			if ticketErr != nil {
				continue
			}
			wrapper := ""
			if ticket.Wrapper != nil {
				wrapper = " behind a wrapper"
			}
			if !ExecRegistryCoversProvider(ticket.Provider) || wrapper != "" {
				state := refuse("seat_live_or_unverified")
				state.Remedy = "AMQ cannot see whether seat " + handle + " (" + ticket.Provider + ")" + wrapper + " was restarted by hand through amq coop exec, so it does not restore team " + filepath.Base(root.Base()) + ". Exit every seat of this team, then run: amq launch --session " + shellQuote(filepath.Base(root.Base())) + " --launcher " + shellQuote(b.Backend) + " --resume-only from its project."
				return state
			}
		}
	}
	if sameBoot && !options.AllowSameBoot {
		state := refuse("layout_absent_same_boot")
		state.Remedy = "Run amq launch resume --all --same-boot to restore crash or hand-closed terminals after proving every seat ended."
		return state
	}
	if b.Backend == LauncherGhostty {
		if handle, reason := ghosttyAbsentLayoutRefusal(root, b, holder.BootID, options.AllowSameBoot); reason != "" {
			state := refuse(reason)
			switch reason {
			case "current_boot_seat_closed":
				state.Remedy = "Seat " + handle + " was closed on the current boot. The closed layout will not be recreated. Use amq launch --session " + filepath.Base(root.Base()) + " --resume-only explicitly only if restarting it is intended."
			case "joined_seat_never_started":
				state.Remedy = "Seat " + handle + " was joined but never started. Run amq launch --session " + filepath.Base(root.Base()) + " from its project directory to reopen it."
			default:
				state.Remedy = "Inspect the execution evidence for seat " + handle + " and repair it before resuming " + filepath.Base(root.Base()) + "."
			}
			return state
		}
	}
	refused := team.live
	if refused == nil && sameBoot {
		refused = team.local
		for _, handle := range seatHandles {
			if refused != nil {
				break
			}
			seat := inspectSeatEnd(root, handle)
			if seat.state == LeaseMissing && !boundHandles[handle] {
				continue
			}
			if seat.state != LeaseStale {
				refused = &seat
			}
		}
	}
	if refused == nil {
		refused = team.unproven
	}
	if refused != nil {
		state := refuse("seat_live_or_unverified")
		state.Remedy = refused.refusal()
		if sameBoot && refused.state == LeaseMissing {
			state.Remedy = "Seat " + refused.handle + " has no execution ticket. Exit every seat of this team first, then run amq launch --session " + shellQuote(filepath.Base(root.Base())) + " --launcher " + shellQuote(b.Backend) + " --resume-only from its project."
		} else if sameBoot && refused.state != LeaseValid {
			state.Remedy = refused.sameBootRefusal()
		}
		return state
	}
	record, observation, listErr := InspectRegisteredExecsForReboot(root, handles, sameBoot)
	if listErr != nil {
		state := refuse("runtime_unverified")
		state.Remedy = listErr.Error()
		return state
	}
	if observation.State != ManagedExecNotRunning {
		state := refuse("seat_live_or_unverified")
		_, why := InspectHolder(record.Holder)
		state.Remedy = SeatExitRefusal(record.Me, record.Holder, why).Error()
		return state
	}
	if boot == BootIDMismatch || sameBoot && options.AllowSameBoot {
		for _, handle := range seatHandles {
			identity, identityErr := agentidentity.ReadPinned(root, handle)
			if errors.Is(identityErr, os.ErrNotExist) {
				continue
			}
			if identityErr != nil {
				state := refuse("runtime_unverified")
				state.Remedy = "AMQ cannot read the last coop exec identity for seat " + handle + ": " + identityErr.Error() + ". Exit every seat of this team, then run: amq launch --session " + shellQuote(filepath.Base(root.Base())) + " --launcher " + shellQuote(b.Backend) + " --resume-only from its project."
				return state
			}
			if identity.Wrapper == "" && ExecRegistryCoversProvider(identity.Harness) {
				continue
			}
			if boot == BootIDMismatch {
				observed, observedErr := time.Parse(time.RFC3339Nano, identity.ObservedAt)
				bootAt, bootErr := CurrentBootTime()
				if observedErr != nil {
					identityErr = observedErr
				} else if bootErr != nil {
					identityErr = bootErr
				}
				if identityErr != nil {
					state := refuse("runtime_unverified")
					state.Remedy = "AMQ cannot compare the last coop exec identity for seat " + handle + " with the boot time: " + identityErr.Error() + ". Exit every seat of this team, then run: amq launch --session " + shellQuote(filepath.Base(root.Base())) + " --launcher " + shellQuote(b.Backend) + " --resume-only from its project."
					return state
				}
				if !observed.After(bootAt) {
					continue
				}
			}
			detail := identity.Harness
			if detail == "other" && identity.Wrapper == "" {
				detail = "an unknown program"
			}
			if identity.Wrapper != "" {
				detail += " behind " + identity.Wrapper
			}
			state := refuse("seat_live_or_unverified")
			state.Remedy = "AMQ cannot prove that seat " + handle + " ended after it was last started as " + detail + ". Exit every seat of this team, then run: amq launch --session " + shellQuote(filepath.Base(root.Base())) + " --launcher " + shellQuote(b.Backend) + " --resume-only from its project."
			return state
		}
	}
	reason := "previous_boot_layout_absent"
	remedy := rebootResumeRemedy
	if sameBoot {
		reason = "same_boot_layout_absent"
		remedy = "Run amq launch resume --all --same-boot to restore the eligible sessions."
	}
	return RebootState{Status: "eligible", Reason: reason, Generation: b.EffectiveGeneration(), Remedy: remedy}
}

func ghosttyAbsentLayoutRefusal(root *fsq.DeliveryRoot, binding BindingRecord, currentBoot string, allowClosed bool) (string, string) {
	seen := map[string]bool{}
	for _, resource := range binding.Resources.Resources {
		handle := resource.Agent
		if handle == "" || seen[handle] {
			continue
		}
		seen[handle] = true
		ticket, err := LoadExecutionTicket(root, handle)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return handle, "seat_evidence_unreadable"
		}
		if ticket.GhosttySeat == nil {
			continue
		}
		if ticket.GhosttySeat.Holder == nil {
			if ticket.LaunchNonce != binding.LaunchNonce {
				if ticket.State == ExecutionPending && ticket.GhosttySeat.Layout == binding.LaunchNonce && ticket.GhosttySeat.Terminal == "" {
					return handle, "joined_seat_never_started"
				}
				if !allowClosed {
					return handle, "current_boot_seat_closed"
				}
			}
			continue
		}
		switch CompareBootID(ticket.GhosttySeat.Holder.BootID, currentBoot) {
		case BootIDMatch:
			if !allowClosed {
				return handle, "current_boot_seat_closed"
			}
		case BootIDUnknown:
			return handle, "boot_identity_uncertain"
		}
	}
	return "", ""
}

func bindingAgentHandles(binding BindingRecord) []string {
	handles := make([]string, 0, len(binding.Resources.Resources))
	seen := map[string]bool{}
	for _, resource := range binding.Resources.Resources {
		if resource.Agent != "" && !seen[resource.Agent] {
			seen[resource.Agent] = true
			handles = append(handles, resource.Agent)
		}
	}
	slices.Sort(handles)
	return handles
}

func recoveredBootHolders(root *fsq.DeliveryRoot, handles []string, currentBoot string) bool {
	if len(handles) == 0 {
		return false
	}
	for _, handle := range handles {
		ticket, err := LoadExecutionTicket(root, handle)
		if err != nil || ticket.GhosttySeat == nil || ticket.GhosttySeat.Holder == nil {
			return false
		}
		holder := *ticket.GhosttySeat.Holder
		state, _ := InspectHolder(holder)
		if state == LeaseUnverified || CompareBootID(holder.BootID, currentBoot) != BootIDMatch {
			return false
		}
	}
	return true
}

// NeedsRecoveredBootHeal reports whether an apply can write a recovered boot
// transition. Read failures return false and preserve InspectReboot's refusal.
func NeedsRecoveredBootHeal(root *fsq.DeliveryRoot, host string) bool {
	binding, err := LoadBinding(root)
	if err != nil {
		return false
	}
	current, err := currentHolder()
	if err != nil || binding.Backend != LauncherGhostty || compareHostIdentity(binding.HostIdentity, currentHostIdentity(host)) != identityMatch ||
		CompareBootID(binding.BootID, current.BootID) != BootIDMismatch {
		return false
	}
	if _, present, err := loadOptionalJournal(root); err != nil || present {
		return false
	}
	return recoveredBootHolders(root, bindingAgentHandles(binding), current.BootID)
}

// HealRecoveredBoot advances a recovered Ghostty binding after a crash or
// cleanup lost the final seat's candidate. Every bound holder must be valid
// or stale on the current boot; other or unverified evidence leaves it unchanged.
func HealRecoveredBoot(root *fsq.DeliveryRoot, host, expectedGeneration string, outer ...*zapgate.Handle) (healed bool, returned error) {
	if !NeedsRecoveredBootHeal(root, host) {
		return false, nil
	}
	nonce, err := generateNonce()
	if err != nil {
		return false, err
	}
	lease, err := AcquireLease(root, nonce, outer...)
	if err != nil {
		return false, err
	}
	defer func() { returned = errors.Join(returned, lease.Release()) }()
	binding, err := LoadBinding(root)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if expectedGeneration != "" && binding.EffectiveGeneration() != expectedGeneration {
		return false, ErrRecoveryBindingChanged
	}
	handles := bindingAgentHandles(binding)
	if len(handles) == 0 {
		return false, nil
	}
	if err := lease.LockHandles(handles...); err != nil {
		return false, err
	}
	if _, present, err := loadOptionalJournal(root); err != nil || present {
		return false, err
	}
	binding, err = LoadBinding(root)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if expectedGeneration != "" && binding.EffectiveGeneration() != expectedGeneration {
		return false, ErrRecoveryBindingChanged
	}
	current, err := currentHolder()
	if err != nil {
		return false, err
	}
	if binding.Backend != LauncherGhostty || compareHostIdentity(binding.HostIdentity, currentHostIdentity(host)) != identityMatch ||
		CompareBootID(binding.BootID, current.BootID) != BootIDMismatch {
		return false, nil
	}
	if !recoveredBootHolders(root, handles, current.BootID) {
		return false, nil
	}
	binding.BootID = current.BootID
	if err := WriteBinding(root, lease, binding); err != nil {
		return false, err
	}
	return true, nil
}

func previousBootRecoverySeatEligible(root *fsq.DeliveryRoot, binding BindingRecord, handle string) bool {
	ticket, err := LoadExecutionTicket(root, handle)
	if err != nil || ticket.GhosttySeat == nil || ticket.GhosttySeat.Holder == nil {
		return false
	}
	holder := *ticket.GhosttySeat.Holder
	state, _ := InspectHolder(holder)
	return state == LeaseStale && CompareBootID(holder.BootID, binding.BootID) == BootIDMatch
}

// previousBootGhosttySeatRecovery limits present-layout recovery to holders
// that died with the binding's boot. Mixed stale boots refuse because the
// ordinary recovery path selects every stale seat, including current-boot ones.
func previousBootGhosttySeatRecovery(root *fsq.DeliveryRoot, binding BindingRecord) (bool, string, string) {
	seen := map[string]bool{}
	previous, mixed := false, ""
	for _, resource := range binding.Resources.Resources {
		handle := resource.Agent
		if handle == "" || seen[handle] {
			continue
		}
		seen[handle] = true
		ticket, err := LoadExecutionTicket(root, handle)
		if err != nil || ticket.GhosttySeat == nil || ticket.GhosttySeat.Holder == nil || ticket.GhosttySeat.Holder.BootID == "" {
			return false, RebootReasonSeatRecoveryUnavailable, handle
		}
		holder := *ticket.GhosttySeat.Holder
		state, _ := InspectHolder(holder)
		if state == LeaseUnverified {
			return false, RebootReasonSeatRecoveryUnavailable, handle
		}
		if state != LeaseStale {
			continue
		}
		if CompareBootID(holder.BootID, binding.BootID) != BootIDMatch {
			mixed = handle
			continue
		}
		previous = true
	}
	if previous && mixed != "" {
		return false, RebootReasonMixedBootStaleSeats, mixed
	}
	return previous, "", ""
}

func (b *TmuxBackend) VerifyTerminalsAbsent(ctx context.Context, binding BindingRecord) error {
	if err := b.validateBindingContext(binding); err != nil {
		return err
	}
	ids := tmuxOwnedPaneIDs(binding)
	if len(ids) == 0 || len(ids) != boundAgentCount(binding.Resources.Resources) {
		return errOwnedPaneIdentityUnavailable
	}
	// Pane numbers restart at zero with each tmux server. Inspect the
	// generation and pane ID together so that an earlier batch member
	// starting a fresh server cannot make a reused number look live.
	epoch, started := parseTmuxEpoch(binding), tmuxServerStart(binding)
	if !positiveTmuxNumber(epoch) || !positiveTmuxNumber(started) {
		return errOwnedPaneIdentityUnavailable
	}
	raw, err := b.run(ctx, b.args("list-panes", "-a", "-F", tmuxFormat("pid", "start_time", "pane_id"))...)
	if err != nil {
		if tmuxNoServer(raw, b.socketPath(), err) {
			return nil
		}
		return err
	}
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		fields := strings.Split(line, tmuxFieldSeparator)
		if len(fields) != 3 || !positiveTmuxNumber(fields[0]) || !positiveTmuxNumber(fields[1]) || !tmuxPaneID(fields[2]) {
			return errOwnedPaneIdentityUnavailable
		}
		if fields[0] == epoch && fields[1] == started && slices.Contains(ids, fields[2]) {
			return fmt.Errorf("bound pane %s exists", fields[2])
		}
	}
	return nil
}

func (b *GhosttyBackend) VerifyTerminalsAbsent(ctx context.Context, binding BindingRecord) error {
	if err := b.validateBindingContext(binding); err != nil {
		return err
	}
	ids := ghosttyBoundTerminals(binding)
	if len(ids) == 0 || len(ids) != boundAgentCount(binding.Resources.Resources) {
		return errors.New("invalid bound Ghostty terminals")
	}
	n, err := b.countLiveTerminals(ctx, ids)
	if err != nil {
		return err
	}
	if n != 0 {
		return errors.New("bound Ghostty terminals remain")
	}
	return nil
}

func (b *CmuxBackend) VerifyTerminalsAbsent(ctx context.Context, binding BindingRecord) error {
	if err := b.validateBindingContext(binding); err != nil {
		return err
	}
	ids := cmuxOwnedSurfaceIDs(binding)
	if len(ids) == 0 || len(ids) != boundAgentCount(binding.Resources.Resources) {
		return errors.New("invalid bound cmux surfaces")
	}
	return b.verifySurfacesAbsent(ctx, ids)
}

func (b *RexBackend) VerifyTerminalsAbsent(ctx context.Context, binding BindingRecord) error {
	ids, err := rexBoundBlocks(binding)
	if err != nil {
		return err
	}
	if len(ids) == 0 || len(ids) != boundAgentCount(binding.Resources.Resources) || binding.Profile != RexProfile().Identity() {
		return errors.New("invalid bound Rex panes")
	}
	inv, err := b.inventory(ctx)
	if err != nil {
		return err
	}
	if err := checkBindingContext(binding, LauncherRex, RexProfile(), b.hostname, func() string { return rexInstancePrefix + inv.Instance }, "rex server is unreachable"); err != nil {
		return err
	}
	if inv.live(ids) != 0 {
		return errors.New("bound Rex panes remain")
	}
	return nil
}
