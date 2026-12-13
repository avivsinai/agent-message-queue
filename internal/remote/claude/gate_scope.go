package claude

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/gateconfig"
	"github.com/avivsinai/agent-message-queue/internal/gatefacts"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
)

// gateScope is the authorized root and actor for one hook invocation. A
// mailbox binding determines a queue scope; a native session shares the user
// policy and approval state under the AMQ home.
type gateScope struct {
	actor       string
	root        *fsq.DeliveryRoot
	membership  actiongate.RootScope
	policy      gate.Policy
	policyRoot  string
	queue       bool
	agents      []string
	agentsKnown bool
	agentsErr   error
	// readErr refuses new grants while retaining the last good policy. It does
	// not prevent completion of an already-authorized attempt.
	readErr error
}

func openGateScope(home, session string) (*gateScope, error) {
	rootPath, actor := strings.TrimSpace(os.Getenv(sessionpin.EnvRoot)), strings.TrimSpace(os.Getenv(sessionpin.EnvMe))
	queue := rootPath != "" && actor != ""
	if !queue {
		actor = "native"
	}
	if rootPath == "" {
		if err := sessionguard.VerifyEnvPin(""); err != nil {
			return nil, err
		}
	}
	if queue {
		if name, err := dialog.FindBinding(rootPath, actor, session); err != nil {
			return nil, err
		} else if name != "" {
			bound, err := binding.ReadNamed(name)
			if err != nil {
				return nil, err
			}
			if bound.Carrier == binding.CarrierMailbox {
				actor = bound.Handle
			}
		}
	}
	scope := &gateScope{actor: actor, policyRoot: rootPath, queue: queue}
	if queue {
		root, membership, err := openQueueGateRoot(rootPath)
		if err != nil {
			return nil, err
		}
		if err := fsq.ValidateHandle(actor); err != nil {
			_ = root.Close()
			return nil, err
		}
		scope.root, scope.membership = root, membership
	} else {
		path := amqhome.Under(home)
		root, err := gateconfig.OpenNativeRoot(path)
		if err != nil {
			if os.IsNotExist(err) {
				return scope, nil
			}
			return nil, err
		}
		scope.root = root
	}
	scope.refresh()
	return scope, nil
}

// refresh reads the latest policy through the same authorized capability. A
// refused edit retains the last good value; decision paths also see readErr
// and therefore cannot silently turn a failed read into a new approval.
func (s *gateScope) refresh() {
	var policy gate.Policy
	var err error
	if s.policyRoot != "" && !s.queue {
		policy, err = gateconfig.RootAtPath(s.policyRoot, sessionguard.VerifyEnvPinOn)
	} else if s.root == nil {
		policy = gate.Policy{}
	} else if s.queue {
		if err = sessionguard.VerifyEnvPinOn(s.root); err == nil {
			var agentsErr error
			policy, s.agents, agentsErr, err = gateconfig.RootWithAgents(s.root)
			s.agentsKnown = agentsErr == nil
			s.agentsErr = agentsErr
		}
	} else {
		policy, err = gateconfig.NativeRoot(s.root)
	}
	if err == nil {
		s.policy = policy
	}
	s.readErr = err
}

func (s *gateScope) Close() {
	if s != nil && s.root != nil {
		_ = s.root.Close()
	}
}

func (s *gateScope) factScope() gatefacts.QueueScope {
	if s == nil || !s.queue || s.root == nil {
		return gatefacts.QueueScope{}
	}
	scope := gatefacts.QueueScope{Queue: true, Agents: s.agents, AgentsKnown: s.agentsKnown, Err: s.agentsErr}
	if base := s.membership.BaseRoot; base != "" && base != s.root.Base() {
		scope.ReadBase = func() ([]string, bool, error) {
			_, agents, agentsErr, err := gateconfig.RootAtPathWithAgents(base, nil)
			return agents, agentsErr == nil && err == nil, errors.Join(err, agentsErr)
		}
	}
	return scope
}

func (s *gateScope) Store() *actiongate.Store {
	if s == nil || s.root == nil {
		return nil
	}
	return actiongate.NewStore(s.root, s.membership)
}

// verifyBinding matches a receiver binding to the already-verified gate scope.
// dialogName has established the binding's session or owning harness process.
func (s *gateScope) verifyBinding(name, session string) error {
	bound, err := binding.ReadNamed(name)
	if err != nil {
		return err
	}
	if s.queue {
		if s.root == nil || filepath.Clean(bound.Root) != filepath.Clean(s.root.Base()) || bound.Handle != s.actor || bound.Carrier != binding.CarrierMailbox {
			return fmt.Errorf("approval dialog binding belongs to another seat")
		}
		if bound.HarnessSession != "" && bound.HarnessSession != session {
			return fmt.Errorf("approval dialog binding belongs to another session")
		}
		return nil
	}
	if bound.Carrier == binding.CarrierMailbox {
		return fmt.Errorf("a mailbox binding does not authenticate a native seat")
	}
	if bound.Harness != "" && bound.Harness != harnessClaude {
		return fmt.Errorf("approval binding belongs to another harness")
	}
	if bound.NativeSession != session && bound.AppServer.Thread != session {
		holder := claudeAncestor(hookAncestors(), session)
		if bound.Holder.PID <= 0 || bound.Holder != holder {
			return fmt.Errorf("native approval binding belongs to another session")
		}
	}
	return nil
}

func openQueueGateRoot(path string) (*fsq.DeliveryRoot, actiongate.RootScope, error) {
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		return nil, actiongate.RootScope{}, err
	}
	root, err := fsq.OpenDeliveryRoot(path, identity)
	if err != nil {
		return nil, actiongate.RootScope{}, err
	}
	if err := sessionguard.VerifyEnvPinOn(root); err != nil {
		_ = root.Close()
		return nil, actiongate.RootScope{}, err
	}
	base := root.Base()
	_, hasSession := os.LookupEnv(sessionpin.EnvSession)
	_, hasRootID := os.LookupEnv(sessionpin.EnvRootID)
	_, hasBaseID := os.LookupEnv(sessionpin.EnvBaseRootID)
	if hasSession || hasRootID || hasBaseID {
		// VerifyEnvPinOn has already authenticated this pin. An ambient base
		// without session or identity evidence is not queue membership.
		base = strings.TrimSpace(os.Getenv(sessionpin.EnvBaseRoot))
	}
	membership, err := actiongate.QueueRootScope(base, strings.TrimSpace(os.Getenv(sessionpin.EnvSession)))
	if err != nil {
		_ = root.Close()
		return nil, actiongate.RootScope{}, err
	}
	return root, membership, nil
}
