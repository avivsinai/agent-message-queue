package cli

import (
	"os"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// A missing or unreadable session stays distinguishable from an empty queue.
type doctorFactsRow struct {
	Ops   *doctorFacts `json:"ops,omitempty"`
	Error string       `json:"error,omitempty"`
}

type doctorFacts struct {
	Agents       []opsAgent       `json:"agents"`
	OperatorGate *opsOperatorGate `json:"operator_gate,omitempty"`
}

func writeDoctorFacts() error {
	root, err := resolveDefaultRoot()
	if err != nil {
		return err
	}
	base, err := sessionBaseRoot(root)
	if err != nil {
		return err
	}
	roots, err := thread.SessionRoots(base)
	if err != nil {
		return err
	}
	now := time.Now()
	// One coop-exec scan serves every seat of every root in this run.
	scan := new(harnessidentity.ExecCurrentScan)
	rows := make(map[string]doctorFactsRow, len(roots)+1)
	read := func(root string, baseQueue bool) {
		scope := inventoryDeliveryRoot(root, opsDeclarationBase(root))
		if scope.Err != nil {
			rows[root] = doctorFactsRow{Error: scope.Err.Error()}
			return
		}
		if baseQueue && len(scope.Agents) == 0 {
			return
		}
		// A root that cannot be pinned reports no doorbell, as in doctor --ops.
		identity, err := fsq.SnapshotDeliveryRoot(root)
		var deliveryRoot *fsq.DeliveryRoot
		if err == nil {
			if deliveryRoot, err = fsq.OpenDeliveryRoot(root, identity); err == nil {
				defer func() { _ = deliveryRoot.Close() }()
			}
		}
		facts := doctorFacts{OperatorGate: checkOperatorGate(root, now)}
		for _, row := range opsAgentRows(root, scope) {
			agent, _ := readOpsAgentFacts(root, deliveryRoot, row, now, scan)
			facts.Agents = append(facts.Agents, agent)
		}
		rows[root] = doctorFactsRow{Ops: &facts}
	}
	for _, root := range roots {
		read(root.Root, false)
	}
	read(base, true)
	return writeJSON(os.Stdout, rows)
}
