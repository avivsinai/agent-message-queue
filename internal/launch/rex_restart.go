package launch

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// sameLayoutAfterRestart answers, reading only, whether binding is the same
// Rex layout on server generation instance after a restart of the same
// server: the same backend and profile, the server's host id the binding
// records, the bound tab under its launch's name, holding exactly the bound
// panes, and every seat's recorded exec in that tab on the generation the
// binding names. It returns the binding moved to instance, recording the
// generation it was adopted from, or why it is not the same layout.
func (b *RexBackend) sameLayoutAfterRestart(r ReconcileRequest, binding BindingRecord, instance string) (BindingRecord, string, bool) {
	no := func(format string, args ...any) (BindingRecord, string, bool) {
		return BindingRecord{}, fmt.Sprintf(format, args...), false
	}
	previous, ok := strings.CutPrefix(binding.InstanceIdentity, rexInstancePrefix)
	if binding.Backend != LauncherRex || binding.Profile != RexProfile().Identity() || !ok || !validUUID(previous) {
		return no("the binding is not a Rex layout of profile %s", RexProfile().Identity())
	}
	host := rexBoundHost(binding)
	if host == "" {
		return no("the binding records no Rex host id")
	}
	window, nonce, err := parseRexWindowResource(binding)
	if err != nil || nonce != binding.LaunchNonce {
		return no("the binding names no Rex tab of its launch")
	}
	bound, err := rexBoundBlocks(binding)
	if err != nil || len(bound) == 0 {
		return no("the binding names no Rex panes")
	}
	name, err := rexWindowName(r.ProjectRoot, r.Session, binding.LaunchNonce)
	if err != nil {
		return no("the Rex tab name cannot be derived: %v", err)
	}
	ctx, cancel := context.WithTimeout(r.Context, backendCommandTimeout)
	defer cancel()
	inv, err := b.inventory(ctx)
	if err != nil {
		return no("the Rex inventory cannot be read: %v", err)
	}
	if rexInstancePrefix+inv.Instance != instance {
		return no("the Rex server generation changed during the check")
	}
	if inv.Host != host {
		return no("the Rex server's host id is %q, not %s as the binding records", inv.Host, host)
	}
	tab, ok := inv.layoutWindow(window, binding)
	if !ok {
		return no("Rex tab %s is absent", window)
	}
	if tab.Label != name && !rexSharesTab(binding) {
		return no("Rex tab %s is named %q, not %q", window, tab.Label, name)
	}
	if !tab.holdsExactly(bound) {
		return no("Rex tab %s does not hold exactly the bound panes %s", window, strings.Join(bound, ", "))
	}
	var seats []string
	for _, resource := range binding.Resources.Resources {
		if resource.Agent == "" {
			continue
		}
		_, pane, err := rexSeatIndex(binding, resource.Agent)
		if err != nil {
			seats = append(seats, fmt.Sprintf("seat %s: %v", resource.Agent, err))
			continue
		}
		t, err := LoadExecutionTicket(r.Root, resource.Agent)
		if err != nil {
			seats = append(seats, fmt.Sprintf("seat %s: its execution ticket does not read: %v", resource.Agent, err))
			continue
		}
		a := t.RexSeat
		if a == nil || a.Block == "" {
			seats = append(seats, fmt.Sprintf("seat %s: no Rex exec is recorded for pane %s", resource.Agent, pane))
		} else if a.Layout != binding.LaunchNonce || a.Window != window || a.Block != pane || a.Instance != strings.ToLower(previous) {
			seats = append(seats, fmt.Sprintf("seat %s: its recorded exec is not in pane %s on generation %s", resource.Agent, pane, previous))
		}
	}
	if len(seats) > 0 {
		return no("%s", strings.Join(seats, "; "))
	}
	adopted := binding
	adopted.InstanceIdentity = instance
	adopted.Resources.Resources = slices.DeleteFunc(slices.Clone(binding.Resources.Resources), func(resource ResourceIdentity) bool {
		return resource.Agent == "" && strings.HasPrefix(resource.OpaqueID, rexRestartedPrefix)
	})
	adopted.Resources.Resources = append(adopted.Resources.Resources, ResourceIdentity{OpaqueID: rexRestartedPrefix + strings.ToLower(previous)})
	if err := adopted.Validate(); err != nil {
		return no("the adopted binding is invalid: %v", err)
	}
	return adopted, "", true
}
