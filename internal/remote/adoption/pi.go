package adoption

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

const (
	piAdoptionVersion              = 3
	PiAdoptionRequiresPreviousBoot = "pi_adoption_requires_previous_boot"
	PiAdoptionConversationInUse    = "pi_conversation_in_use"
)

type piInspector struct {
	home       func() (string, error)
	bootTime   func() (time.Time, error)
	processes  func(context.Context) ([]piProcess, error)
	processCwd func(int) (string, error)
}

type piProcess struct {
	PID     int
	Command string
}

// NewPi supplies the reboot-only native conversation inspector for launch.
func NewPi() launch.NativeConversationInspector { return &piInspector{} }

func (i *piInspector) InspectNativeConversation(ctx context.Context, request launch.NativeConversationInspection) error {
	if request.Conversation.Provider != launch.PiProvider {
		return refuse(launch.NativeAdoptionUnsupported, fmt.Errorf("provider %q is not pi", request.Conversation.Provider))
	}
	if request.Root == nil || request.Handle == "" || request.ProjectRoot == "" || request.LaunchNonce == "" {
		return refuse(launch.NativeAdoptionSourceUnverified, errors.New("source inspection requires a pinned root, handle, project and generation"))
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return refuse(launch.NativeAdoptionSourceUnverified, err)
	}
	home := i.home
	if home == nil {
		home = os.UserHomeDir
	}
	homePath, err := home()
	if err != nil || !filepath.IsAbs(homePath) {
		return refuse(launch.NativeAdoptionSourceUnreadable, fmt.Errorf("resolve pi home: %w", err))
	}
	path, err := findPiTranscript(filepath.Join(homePath, ".pi"), request.Conversation.ID)
	if err != nil {
		return err
	}
	boot := i.bootTime
	if boot == nil {
		boot = launch.CurrentBootTime
	}
	bootAt, err := boot()
	if err != nil {
		return refuse(PiAdoptionRequiresPreviousBoot, fmt.Errorf("read OS boot time: %w", err))
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return refuse(launch.NativeAdoptionSourceUnreadable, fmt.Errorf("stat pi transcript: %w", err))
	}
	if !info.ModTime().Before(bootAt) {
		return refuse(PiAdoptionRequiresPreviousBoot, fmt.Errorf("pi transcript was modified at %s, not before boot at %s", info.ModTime(), bootAt))
	}
	if err := i.excludeLivePiProcesses(ctx, path, request); err != nil {
		return err
	}
	proof, err := readPiTranscriptProof(ctx, path, request.Conversation.ID)
	if err != nil {
		return err
	}
	if !proof.Complete {
		return refuse(launch.NativeAdoptionSourceIncomplete, errors.New("pi transcript's final assistant turn is not complete"))
	}
	if err := matchWorkingDirectory(proof.Cwd, request); err != nil {
		return err
	}
	// Recheck the OS facts after transcript parsing, immediately before the
	// launch layer's ordinary pre-commit recheck repeats this inspection.
	current, err := os.Lstat(path)
	if err != nil || !current.ModTime().Before(bootAt) || current.Size() != info.Size() {
		return refuse(launch.NativeAdoptionSourceUnverified, errors.New("pi transcript changed during adoption proof"))
	}
	return i.excludeLivePiProcesses(ctx, path, request)
}

func (i *piInspector) excludeLivePiProcesses(ctx context.Context, transcript string, request launch.NativeConversationInspection) error {
	list := i.processes
	if list == nil {
		list = listPiProcesses
	}
	processes, err := list(ctx)
	if err != nil {
		return refuse(launch.NativeAdoptionSourceUnverified, fmt.Errorf("enumerate live pi processes: %w", err))
	}
	cwd := i.processCwd
	if cwd == nil {
		cwd = launch.ProcessCwd
	}
	for _, process := range processes {
		if strings.Contains(process.Command, request.Conversation.ID) || strings.Contains(process.Command, transcript) {
			return refuse(PiAdoptionConversationInUse, fmt.Errorf("live pi process %d names this conversation", process.PID))
		}
		actual, err := cwd(process.PID)
		if err != nil {
			return refuse(launch.NativeAdoptionSourceUnverified, fmt.Errorf("inspect live pi process %d cwd: %w", process.PID, err))
		}
		canonical, _, err := canonicalDirectory(actual)
		if err != nil {
			return refuse(launch.NativeAdoptionSourceUnverified, fmt.Errorf("canonicalize live pi process %d cwd: %w", process.PID, err))
		}
		if canonical == request.Cwd {
			return refuse(PiAdoptionConversationInUse, fmt.Errorf("live pi process %d runs in the declared cwd", process.PID))
		}
	}
	return nil
}

func listPiProcesses(ctx context.Context) ([]piProcess, error) {
	output, err := exec.CommandContext(ctx, "/bin/ps", "-axo", "pid=,command=").Output()
	if err != nil {
		return nil, err
	}
	var processes []piProcess
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil || pid <= 0 {
			return nil, fmt.Errorf("unreadable process row %q", line)
		}
		command := strings.Join(fields[1:], " ")
		base := filepath.Base(fields[1])
		provider, providerErr := launch.ManagedProvider(fields[1])
		if providerErr != nil {
			return nil, fmt.Errorf("identify process %d provider: %w", pid, providerErr)
		}
		if provider == launch.PiProvider || base == "amit" ||
			(strings.Contains(command, "node") && (strings.Contains(command, "/amit") || strings.Contains(command, "pi-coding-agent"))) {
			processes = append(processes, piProcess{PID: pid, Command: command})
		}
	}
	return processes, nil
}

type piSessionHeader struct {
	Type    string          `json:"type"`
	Version json.RawMessage `json:"version"`
	ID      string          `json:"id"`
	Cwd     string          `json:"cwd"`
}

func readPiTranscriptProof(ctx context.Context, path, nativeID string) (struct {
	Identity string
	Cwd      string
	Complete bool
}, error) {
	empty := struct {
		Identity string
		Cwd      string
		Complete bool
	}{}
	file, info, err := fsq.OpenRegularNoFollowBounded(path, 0)
	if err != nil {
		return empty, refuse(launch.NativeAdoptionSourceUnreadable, err)
	}
	defer func() { _ = file.Close() }()
	identity, err := fsq.StableFileIdentityInfo(info)
	if err != nil {
		return empty, refuse(launch.NativeAdoptionSourceUnreadable, err)
	}
	reader := bufio.NewReaderSize(file, 64<<10)
	headerLine, err := readPiAdoptionLine(reader)
	if err != nil {
		return empty, refuse(launch.NativeAdoptionSourceUnreadable, err)
	}
	var header piSessionHeader
	if json.Unmarshal(headerLine, &header) != nil || header.Type != "session" || string(header.Version) != strconv.Itoa(piAdoptionVersion) || header.ID != nativeID || header.Cwd == "" {
		return empty, refuse(launch.NativeAdoptionSourceUnreadable, errors.New("invalid or mismatched pi session header"))
	}
	complete := false
	for {
		if err := ctx.Err(); err != nil {
			return empty, refuse(launch.NativeAdoptionSourceUnverified, err)
		}
		raw, err := readPiAdoptionLine(reader)
		if errors.Is(err, io.EOF) {
			if len(raw) != 0 {
				return empty, refuse(launch.NativeAdoptionSourceIncomplete, errors.New("pi transcript ends with an unterminated line"))
			}
			break
		}
		if err != nil {
			return empty, refuse(launch.NativeAdoptionSourceUnreadable, err)
		}
		if !bytes.Contains(raw, []byte(`"assistant"`)) {
			continue
		}
		var row struct {
			Type    string
			Message struct{ Role, StopReason string }
		}
		if json.Unmarshal(raw, &row) != nil || row.Type != "message" || row.Message.Role != "assistant" {
			continue
		}
		switch row.Message.StopReason {
		case "stop":
			complete = true
		case "toolUse", "error":
			complete = false
		}
	}
	current, err := fsq.StableFileIdentity(path)
	if err != nil || current != identity {
		return empty, refuse(launch.NativeAdoptionSourceUnreadable, errors.New("pi transcript changed during inspection"))
	}
	empty.Identity, empty.Cwd, empty.Complete = identity, header.Cwd, complete
	return empty, nil
}

func readPiAdoptionLine(reader *bufio.Reader) ([]byte, error) {
	line, err := reader.ReadBytes('\n')
	if len(line) > 16<<20 {
		return nil, errors.New("pi transcript line exceeds 16 MiB")
	}
	return bytes.TrimSuffix(line, []byte{'\n'}), err
}

func findPiTranscript(home, nativeID string) (string, error) {
	if !harness.ValidPiSessionID(nativeID) || !filepath.IsAbs(home) {
		return "", refuse(launch.NativeAdoptionInvalidID, errors.New("invalid pi session or home"))
	}
	var matches []string
	err := filepath.WalkDir(filepath.Join(home, "agent", "sessions"), func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 || filepath.Ext(path) != ".jsonl" ||
			(entry.Name() != nativeID+".jsonl" && !strings.HasSuffix(entry.Name(), "_"+nativeID+".jsonl")) {
			return nil
		}
		matches = append(matches, path)
		return nil
	})
	if err != nil {
		return "", refuse(launch.NativeAdoptionSourceUnreadable, fmt.Errorf("enumerate pi sessions: %w", err))
	}
	if len(matches) != 1 {
		return "", refuse(launch.NativeAdoptionSourceUnverified, fmt.Errorf("found %d native pi transcripts", len(matches)))
	}
	return matches[0], nil
}
