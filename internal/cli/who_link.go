package cli

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge/link"
	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
)

// Select the delivery root before the local display code can widen it to
// the whole project. Peers never receive an operator's --session filter.
func runWhoAll(root, session string, jsonOutput bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), whoAllBudget)
	defer cancel()
	p, err := link.New(root, func(err error) { fmt.Fprintln(os.Stderr, "amq who:", err) })
	if err != nil {
		return err
	}
	if bound := p.Scope.Session(); bound != "" && session != "" && session != bound {
		return NotFoundError("session %q is outside this link", session)
	}
	bindings := p.Bindings(linkipc.Who)
	peers := make([]whoPeer, len(bindings))
	project := ""
	for i, b := range bindings {
		host, err := xferv3.ParseHost(b.Host)
		if err != nil {
			return fmt.Errorf("invalid paired link host: %w", err)
		}
		label, err := p.Project(b)
		if err != nil {
			// A replaced root or wrong session has no safe cache key.
			// Other pairs can still answer.
			peers[i].Unavailable = err
			label = "unknown"
		} else if project == "" {
			project = label
		} else if project != label {
			project = "local"
		}
		peers[i].LinkID = b.ID
		peers[i].Binding = xferv3.WhoBinding{Issuer: host, Project: label, Scope: p.Scope}
	}
	if project == "" {
		project = "local"
	}
	local, err := p.LocalWho(project)
	if err != nil {
		return err
	}
	req := whoAllRequest{
		Local: whoLocal{Base: p.Base, Binding: local},
		Peers: peers, Session: session, JSON: jsonOutput,
		Now: time.Now, Out: os.Stdout, Notes: os.Stderr,
	}
	// A missing or outdated companion is a miss for each current binding.
	// It does not erase the last signed list or make a local result remote.
	var unavailable error
	if len(bindings) > 0 {
		unavailable = link.CheckInstalled(cliVersion)
		if unavailable == nil {
			unavailable = link.CheckListener()
		}
	}
	var wg sync.WaitGroup
	lookup, stop := context.WithTimeout(ctx, whoAllBudget-whoExchangeBudget)
	defer stop()
	for i, b := range bindings {
		peer := &peers[i]
		if peer.Unavailable != nil {
			continue
		}
		wg.Go(func() {
			peer.Unavailable = p.Current(lookup, b, func(pair xferv3.Pairing) error {
				peer.Pairing, peer.Key, peer.Binding.Generation = pair.Digest, pair.SigningKey, pair.Generation
				return nil
			})
			peer.Open = func(ctx context.Context) (whoLink, error) {
				if unavailable != nil {
					return whoLink{}, unavailable
				}
				deadline, _ := ctx.Deadline()
				x, err := p.Dial(ctx, b, deadline)
				if err != nil {
					return whoLink{}, err
				}
				return whoLink{Session: x.Session, Conn: x, Finish: x.Finish}, nil
			}
			peer.WhileCurrent = func(ctx context.Context, commit func()) error {
				return p.Current(ctx, b, func(xferv3.Pairing) error { commit(); return nil })
			}
		})
	}
	wg.Wait()
	return writeWhoAll(ctx, req)
}
