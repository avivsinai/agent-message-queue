package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/link"
	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

type setupChoices struct {
	host, project, allow string
	ca                   string
	public               []string
	routes               linkipc.Routes
	invitation           linkipc.Invitation
}

func (c setupChoices) offer(l setupLocal) linkOffer {
	o := linkOffer{Bridge: l.line, TransportID: l.transport, Project: c.project, Session: l.root.Scope.Session(), Direct: c.public}
	if c.routes.Relay != nil {
		o.Relay = &c.routes.Relay.PublicRelay
	}
	return o
}

// Only the owner's answers set listeners, relay policy and local CA. A
// remote host can supply addresses for its own confirmed transport ID.
func (c setupChoices) routeChange(l setupLocal, peer linkOffer) ([]byte, error) {
	proposed := c.routes
	proposed.Direct = maps.Clone(proposed.Direct)
	// A default follows later listener changes. Only an explicit
	// override should outlive the address it was chosen for.
	if c.invitation.Relay == "" {
		proposed.Share = c.public
		if slices.Equal(proposed.Share, proposed.Listen) {
			proposed.Share = nil
		}
	}
	changed := l.routes == "" || !slices.Equal(proposed.Share, c.routes.Share)
	if len(peer.Direct) > 0 {
		if proposed.Direct == nil {
			proposed.Direct = make(map[string][]string)
		}
		if old, exists := proposed.Direct[peer.TransportID]; exists {
			if !slices.Equal(old, peer.Direct) {
				return nil, fmt.Errorf("direct addresses differ from the existing route. Run amq-bridge link setup again on both computers. On the other computer, share the addresses already saved here: %s", strings.Join(old, ","))
			}
		} else {
			proposed.Direct[peer.TransportID] = peer.Direct
			changed = true
		}
	}
	if err := proposed.Validate(); err != nil {
		return nil, err
	}
	if !changed {
		return nil, nil
	}
	data, err := json.MarshalIndent(proposed, "", "  ")
	if err != nil {
		return nil, err
	}
	if len(data)+1 > linkipc.MaxSettings {
		return nil, errors.New("link.json would exceed the companion size limit")
	}
	return append(data, '\n'), nil
}

type setupPeer struct {
	choices     setupChoices
	local       setupLocal
	pin         peerPin
	line        xferv3.Line
	binding     linkipc.Binding
	routes      []byte
	fingerprint string
	direct      []string
	before      setupRecords
}

// setupRecords captures the mutable peer state the owner saw. Recipient
// order is immaterial, but a change in membership needs fresh approval.
type setupRecords struct {
	paired, bound bool
	recipients    string
}

func recipientSet(raw string) string {
	names := strings.Split(raw, ",")
	slices.Sort(names)
	return strings.Join(names, ",")
}

func (p setupPeer) changeRecipients() bool {
	return p.before.paired && p.before.recipients != recipientSet(p.pin.allowIn)
}

func (c setupChoices) pair(l setupLocal, text string) (setupPeer, error) {
	var p setupPeer
	text = strings.TrimSpace(text)
	remote, line, err := parseOffer(text)
	if err != nil {
		return p, err
	}
	mine := c.offer(l)
	if remote.Project != mine.Project || remote.Session != mine.Session {
		return p, fmt.Errorf("project or session mismatch: you chose project %q, session %q; the other computer chose project %q, session %q. Your own answer may be wrong. Check both queues and project names, run amq-bridge link setup again and exchange new lines", mine.Project, mine.Session, remote.Project, remote.Session)
	}
	if (remote.Relay == nil) != (mine.Relay == nil) || mine.Relay != nil && *remote.Relay != *mine.Relay || (len(remote.Direct) == 0) != (len(mine.Direct) == 0) {
		return p, errors.New("the route types or pinned relays differ; check both operators' network settings")
	}
	own, err := xferv3.ParseLine(l.line)
	if err != nil {
		return p, err
	}
	_, generation, key, err := bridge.ParsePublicIdentity([]byte(line.Record))
	if err != nil {
		return p, err
	}
	_, _, localKey, err := bridge.ParsePublicIdentity([]byte(own.Record))
	if err != nil {
		return p, err
	}
	if remote.TransportID == mine.TransportID || own.X25519 == line.X25519 || bytes.Equal(localKey, key) {
		return p, fmt.Errorf("both computers need distinct keys: %w", errInvalidOffer)
	}
	if line.Host == own.Host {
		return p, fmt.Errorf("both computers use the public host name %q; on one computer run amq-bridge link setup again and change Public host name in the unpaired queue, or choose a new queue if already paired; exchange the new lines", own.Host)
	}
	scope, err := l.root.ScopeName(c.project)
	if err != nil {
		return p, err
	}
	pin, err := makePeerPin(l.root.Path, line.Host, generation, key, line.X25519, c.allow, false, line.Fingerprint())
	if err != nil {
		return p, err
	}
	routes, err := c.routeChange(l, remote)
	if err != nil {
		return p, err
	}
	digest := line.Digest()
	binding := linkipc.Binding{Invitation: c.invitation, Host: line.Host.String(), TransportID: remote.TransportID, Pairing: hex.EncodeToString(digest[:]), Root: l.root.Path, RootID: l.root.ID, Scope: scope}
	ours, err := mine.encode()
	if err != nil {
		return p, err
	}
	p = setupPeer{choices: c, local: l, line: line, pin: pin, binding: binding, routes: routes, direct: remote.Direct, fingerprint: setupFingerprint(ours, text)}
	ctx, cancel := context.WithTimeout(context.Background(), link.Opening)
	defer cancel()
	err = xferv3.WithPairingReadContext(ctx, p.pin.root, line.Host, func() error {
		var err error
		p.before, err = p.existing()
		return err
	})
	return p, err
}

// existing runs once for the display and again with the pairing and map
// locked for commit. An incomplete pin requires explicit operator repair.
func (p setupPeer) existing() (setupRecords, error) {
	var records setupRecords
	state, err := readPinState(p.pin.root, p.line.Host)
	if err != nil {
		return records, err
	}
	if state != nil {
		if !state.matchesIdentity(p.line) {
			return records, fmt.Errorf("incomplete or different pairing for %s; check both identities, use amq-bridge link remove and amq-bridge peer add --replace with the verified peer line, then run setup again", p.line.Host)
		}
		records.paired = true
		records.recipients = recipientSet(state.recipients())
	}
	_, body, err := link.PlanServices(p.binding, true)
	if err != nil {
		return records, err
	}
	if state == nil && body == nil {
		return records, errors.New("binding has no pairing; verify the keys and run amq-bridge link remove before setup")
	}
	records.bound = body == nil
	return records, nil
}

// apply commits the reviewed plan. Keep the helper processes outside these
// locks, and read both sides of the pairing again after any lock wait.
func (p setupPeer) apply() error { return p.applyBefore(context.Background(), time.Time{}) }

// The lifetime covers waits on both queue and binding locks. Recheck it
// inside the final writer section, before creating any trust record.
func (p setupPeer) applyBefore(parent context.Context, expires time.Time) error {
	deadline := time.Now().Add(link.Opening)
	if !expires.IsZero() && expires.Before(deadline) {
		deadline = expires
	}
	if !time.Now().Before(deadline) {
		return errInvite
	}

	if err := p.choices.recheck(p.local.setupState); err != nil {
		return err
	}
	ctx, cancel := context.WithDeadline(parent, deadline)
	defer cancel()
	root := p.local.root
	saving := false
	err := p.withPairingWriter(ctx, func() error {
		return root.Enroll(ctx, p.binding, func() ([]byte, error) {
			if err := p.choices.recheck(p.local.setupState); err != nil {
				return nil, err
			}
			current, err := p.existing()
			if err != nil {
				return nil, err
			}
			if current != p.before {
				return nil, errSetupChanged
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if !time.Now().Before(deadline) {
				return nil, context.DeadlineExceeded
			}
			if !current.paired {
				// A stop after saving the pin must never leave the first
				// courier unable to start on a queue with local mail.
				if p.local.needsAck {
					if err := xferv3.AcknowledgeEmptyLedger(root.Path); err != nil {
						return nil, err
					}
				}
				saving = true
				if err := p.pin.store(); err != nil {
					return nil, err
				}
			} else if p.changeRecipients() {
				if err := xferv3.StorePeer(root.Path, p.pin.peer); err != nil {
					return nil, err
				}
			}
			return p.routes, nil
		})
	})
	// The pin can succeed, or stay in part, before the private map is published.
	if err != nil && saving && p.binding.Invitation.Relay != "" {
		return saveError{p.unconfirmed(err)}
	}
	return err
}

// saveError reports a failure after the first trust write began. Its text says
// what remains on this computer, so no caller may replace it.
type saveError struct{ error }

func (e saveError) Unwrap() error { return e.error }

func (p setupPeer) withPairingWriter(ctx context.Context, run func() error) error {
	root := p.local.root
	lease, err := zapgate.AcquireWriterLeaseContext(ctx, root.Path)
	if err != nil {
		return err
	}
	defer lease.Release()
	if err := root.VerifyRoot(); err != nil {
		return err
	}
	return xferv3.WithPairingWriteContext(ctx, root.Path, p.line.Host, run)
}

// rollback removes only what this invitation published. Reacquire the
// locks in commit order and refuse to remove a changed pin or binding.
// A matching pin that predated this invitation still belongs to the owner.
func (p setupPeer) rollback() error {
	ctx, cancel := context.WithTimeout(context.Background(), link.Opening)
	defer cancel()
	root := p.local.root
	return p.withPairingWriter(ctx, func() error {
		state, err := p.existing()
		if err != nil {
			return err
		}
		if !state.paired {
			return nil
		}
		if state.recipients != recipientSet(p.pin.allowIn) {
			return errSetupChanged
		}
		if state.bound {
			if err := root.Configure(ctx, p.line.Host, "", "", false); err != nil {
				return err
			}
		}
		if p.before.paired {
			return nil
		}
		return removePairing(root.Path, p.line.Host)
	})
}

func (p setupPeer) changes() string {
	var changed []string
	if !p.before.paired {
		changed = append(changed, "bridge/trusted/"+p.binding.Host)
		if p.local.needsAck {
			changed = append(changed, "bridge/empty-ledger.ack")
		}
	}
	if !p.before.paired || p.changeRecipients() {
		changed = append(changed, "bridge/peers/"+p.binding.Host+".json")
	}
	if p.routes != nil {
		changed = append(changed, linkipc.SettingsName)
	}
	if !p.before.bound {
		changed = append(changed, "bindings.json")
	}
	if len(changed) == 0 {
		return "none, all records match"
	}
	return strings.Join(changed, ", ")
}
