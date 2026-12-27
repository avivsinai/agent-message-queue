package cli

import (
	"errors"
	"flag"
	"os"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func runInstructionAnswer(args []string) error {
	fs := flag.NewFlagSet("instruction answer", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Emit the original answer and its provenance")
	idFlag := fs.String("id", "", "Original owner answer ID")
	usage := usageWithFlags(fs, "amq instruction answer <message-id> --json",
		"Read an owner answer delivered to this pinned seat. A qualified ID can name its queue or base.")
	value, handled, err := parseInstructionIDArgs(fs, args, usage, idFlag)
	if handled || err != nil {
		return err
	}
	if value == "" || !*asJSON {
		return UsageError("instruction answer requires one message ID and --json")
	}
	namespace, id, err := instruction.ParseID(value)
	if err != nil {
		return UsageError("instruction answer: %v", err)
	}
	seat, err := pinnedSeat("instruction answer", "recipient seat")
	if err != nil {
		return err
	}
	if namespace != "" {
		namespace = filepath.Clean(namespace)
		if namespace != seat.Root && namespace != seat.BaseRoot {
			return NotFoundError("answer source not reachable from this queue")
		}
	}
	destination, err := openConfigAuthority(seat.Root, seat.RootID)
	if err != nil {
		return err
	}
	defer func() { _ = destination.Close() }()
	var sources []*fsq.DeliveryRoot
	if namespace == "" || namespace == seat.Root {
		sources = append(sources, destination)
	}
	if seat.Root != seat.BaseRoot && (namespace == "" || namespace == seat.BaseRoot) {
		base, err := openConfigAuthority(seat.BaseRoot, seat.BaseRootID)
		if err != nil {
			return err
		}
		defer func() { _ = base.Close() }()
		sources = append(sources, base)
	}
	record, err := instruction.RecipientAnswer(destination, seat.Me, id, sources...)
	if errors.Is(err, instruction.ErrNotFound) {
		return NotFoundError("answer source not reachable from this queue")
	}
	if err != nil {
		return ActionRequiredError("cannot verify original answer delivery to this seat")
	}
	return writeJSON(os.Stdout, struct {
		Record       instruction.Record       `json:"record"`
		Verification instruction.Verification `json:"verification"`
		Permission   string                   `json:"permission_to_execute"`
	}{record, record.Verify(), "not_granted"})
}

// pinnedSeat returns this agent seat's recorded identity. Seat readers take
// identity only from the pin, never from --me or --root.
func pinnedSeat(command, role string) (harnessidentity.Identity, error) {
	inherited := harnessidentity.IdentityFromEnv(os.Environ())
	if !filepath.IsAbs(inherited.Root) || !filepath.IsAbs(inherited.BaseRoot) {
		return inherited, ContextMismatchError("%s requires a pinned queue and base", command)
	}
	seat, err := validateRecordedIdentity(inherited, "this seat's")
	if err != nil {
		return seat, err
	}
	if seat.Me == thread.HumanHandle {
		return seat, ContextMismatchError("%s requires a pinned %s", command, role)
	}
	seat.Root = filepath.Clean(seat.Root)
	seat.BaseRoot = filepath.Clean(seat.BaseRoot)
	return seat, nil
}
