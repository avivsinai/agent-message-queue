package launch

import (
	"fmt"
	"io"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/gateconfig"
	harnessfacts "github.com/avivsinai/agent-message-queue/internal/harness"
)

type gateSeat struct {
	Handle  string
	Harness string
	Reason  string
}

type gateAdmissionError struct {
	seats []gateSeat
}

func (e *gateAdmissionError) Error() string {
	seats := make([]string, 0, len(e.seats))
	for _, seat := range e.seats {
		seats = append(seats, fmt.Sprintf("%q (%s: %s)", seat.Handle, seat.Harness, seat.Reason))
	}
	return fmt.Sprintf("refusing launch with one_way_actions.enabled: ungated seat(s) %s; use a harness listed by 'amq gate status' or disable one_way_actions", strings.Join(seats, ", "))
}

// admitLaunchGates applies the same adapter facts as amq gate status. An
// ungated seat is advisory until the root policy enables one-way actions;
// then starting it would bypass the configured owner gate and is refused.
func admitLaunchGates(root *fsq.DeliveryRoot, seats []gateSeat, warningOutput io.Writer) error {
	if len(seats) == 0 {
		return nil
	}
	policy, err := gateconfig.Root(root)
	if err != nil {
		return fmt.Errorf("read launch gate policy: %w", err)
	}
	ungated := make([]gateSeat, 0)
	for _, seat := range seats {
		status, known := gate.StatusForHarness(seat.Harness)
		if known && status.Adapter {
			continue
		}
		seat.Reason = "no action-gate adapter"
		if known {
			seat.Reason = status.Reason
		}
		ungated = append(ungated, seat)
	}
	if len(ungated) == 0 {
		return nil
	}
	if policy.Enabled {
		return &gateAdmissionError{seats: ungated}
	}
	if warningOutput == nil {
		return nil
	}
	for _, seat := range ungated {
		if _, err := fmt.Fprintf(warningOutput, "warning: launch seat %q uses ungated harness %q (%s); continuing because one_way_actions.enabled is false\n", seat.Handle, seat.Harness, seat.Reason); err != nil {
			return fmt.Errorf("write launch gate warning: %w", err)
		}
	}
	return nil
}

func configuredGateSeats(config ProjectConfig, adapters map[string]HarnessAdapter) []gateSeat {
	seats := make([]gateSeat, 0, len(config.Agents))
	for _, agent := range config.Agents {
		provider := agent.Adapter
		if adapter := adapters[agent.Adapter]; adapter != nil {
			provider = adapter.Name()
		}
		harness := HarnessForProvider(provider)
		if provider == ACPProvider && len(agent.Command) > 0 {
			if facts, ok := harnessfacts.ForExecutable(agent.Command[0]); ok {
				harness = facts.Name
			}
		}
		seats = append(seats, gateSeat{Handle: agent.Handle, Harness: harness})
	}
	return seats
}

func preparedGateSeats(participants []PrepareParticipant) []gateSeat {
	seats := make([]gateSeat, 0, len(participants))
	for _, participant := range participants {
		if participant.Runnable {
			seats = append(seats, gateSeat{Handle: participant.Handle, Harness: HarnessForProvider(participant.Provider)})
		}
	}
	return seats
}
