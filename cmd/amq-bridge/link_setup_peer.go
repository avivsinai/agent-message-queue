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
}

func (c setupChoices) offer(l setupLocal) linkOffer {
	o := linkOffer{Bridge: l.line, Transport: l.transport, Project: c.project, Session: l.root.Scope.Session(), Direct: c.public}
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
	changed := l.routes == ""
	if len(peer.Direct) > 0 {
		if proposed.Direct == nil {
			proposed.Direct = make(map[string][]string)
		}
		if old, exists := proposed.Direct[peer.Transport]; exists {
			if !slices.Equal(old, peer.Direct) {
				return nil, errors.New("direct addresses differ from the existing route; check link.json before pairing")
			}
		} else {
			proposed.Direct[peer.Transport] = peer.Direct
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
	choices       setupChoices
	local         setupLocal
	pin           peerPin
	line          xferv3.Line
	binding       linkipc.Binding
	routes        []byte
	fingerprint   string
	direct        []string
	paired, bound bool
}

func (c setupChoices) pair(l setupLocal, text string) (setupPeer, error) {
	var p setupPeer
	remote, line, err := parseOffer(text)
	if err != nil {
		return p, err
	}
	mine := c.offer(l)
	if remote.Project != mine.Project || remote.Session != mine.Session {
		return p, errors.New("different project or session; check both local queues and project names")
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
	if line.Host == own.Host || remote.Transport == mine.Transport || own.X25519 == line.X25519 || bytes.Equal(localKey, key) {
		return p, errors.New("paste the other computer's offer; both hosts and both sets of keys must be distinct")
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
	binding := linkipc.Binding{Host: line.Host.String(), Peer: remote.Transport, Pairing: hex.EncodeToString(digest[:]), Root: l.root.Path, RootID: l.root.ID, Scope: scope}
	ours, err := mine.encode()
	if err != nil {
		return p, err
	}
	p = setupPeer{choices: c, local: l, line: line, pin: pin, binding: binding, routes: routes, direct: remote.Direct, fingerprint: setupFingerprint(ours, text)}
	ctx, cancel := context.WithTimeout(context.Background(), link.Opening)
	defer cancel()
	err = xferv3.WithPairingReadContext(ctx, p.pin.root, line.Host, func() error {
		var err error
		p.paired, p.bound, err = p.existing()
		return err
	})
	return p, err
}

// existing runs once for the display and again with the pairing and map
// locked for commit. An incomplete pin requires explicit operator repair.
func (p setupPeer) existing() (paired, bound bool, err error) {
	state, err := readPinState(p.pin.root, p.line.Host)
	if err != nil {
		return false, false, err
	}
	if state != nil && !localPinMatches(state, p.line, p.pin.allowIn) {
		return false, false, fmt.Errorf("incomplete or different pairing for %s; check both identities, use amq-bridge dial unlink and amq-bridge peer add --replace with the verified peer line, then run setup again", p.line.Host)
	}
	_, body, err := linkipc.EditServices(p.binding, true)
	if err != nil {
		return false, false, fmt.Errorf("check the existing binding before using amq-bridge dial unlink: %w", err)
	}
	if state == nil && body == nil {
		return false, false, errors.New("binding has no pairing; verify the keys and run amq-bridge dial unlink before setup")
	}
	return state != nil, body == nil, nil
}

// apply commits the reviewed plan. Keep the helper processes outside these
// locks, and read both sides of the pairing again after any lock wait.
func (p setupPeer) apply() error {
	if err := p.choices.recheck(p.local.setupState); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), link.Opening)
	defer cancel()
	root := p.local.root
	lease, err := zapgate.AcquireWriterLeaseContext(ctx, root.Path)
	if err != nil {
		return err
	}
	defer lease.Release()
	if err := root.VerifyRoot(); err != nil {
		return err
	}
	return xferv3.WithPairingWriteContext(ctx, root.Path, p.line.Host, func() error {
		return root.Enroll(ctx, p.binding, func() ([]byte, error) {
			if err := p.choices.recheck(p.local.setupState); err != nil {
				return nil, err
			}
			paired, bound, err := p.existing()
			if err != nil {
				return nil, err
			}
			if paired != p.paired || bound != p.bound {
				return nil, errSetupChanged
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if !paired {
				if err := p.pin.store(); err != nil {
					return nil, err
				}
			}
			return p.routes, nil
		})
	})
}

func (p setupPeer) changes() string {
	var changed []string
	if !p.paired {
		changed = append(changed, "bridge/trusted/"+p.binding.Host, "bridge/peers/"+p.binding.Host+".json")
	}
	if p.routes != nil {
		changed = append(changed, linkipc.SettingsName)
	}
	if !p.bound {
		changed = append(changed, "bindings.json")
	}
	if len(changed) == 0 {
		return "none, all records match"
	}
	return strings.Join(changed, ", ")
}
