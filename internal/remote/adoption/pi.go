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
	home      func() (string, error)
	bootTime  func() (time.Time, error)
	processes func(context.Context) ([]piProcess, error)
}

type providerProcess struct {
	PID int
}

type piProcess = providerProcess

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

func (i *piInspector) excludeLivePiProcesses(ctx context.Context, _ string, _ launch.NativeConversationInspection) error {
	list := i.processes
	if list == nil {
		list = listPiProcesses
	}
	processes, err := list(ctx)
	if err != nil {
		return refuse(launch.NativeAdoptionSourceUnverified, fmt.Errorf("enumerate live pi processes: %w", err))
	}
	if len(processes) != 0 {
		return refuse(PiAdoptionConversationInUse, fmt.Errorf("pi process %d is running; stop every pi process and retry after the source conversation is proven previous-boot", processes[0].PID))
	}
	return nil
}

func listPiProcesses(ctx context.Context) ([]piProcess, error) {
	return listProviderProcesses(ctx, launch.PiProvider)
}

func listProviderProcesses(ctx context.Context, wantedProvider string) ([]providerProcess, error) {
	if err := fullHostProcessVisibility(); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "/bin/ps", "-axo", "pid=")
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	collectorPID := cmd.Process.Pid
	if err := cmd.Wait(); err != nil {
		return nil, err
	}
	return scanProviderProcesses(stdout.String(), collectorPID, wantedProvider, piProcessInspection{
		executable: launch.ProcessExecutable,
		args:       launch.ProcessArgs,
		gone:       processGone,
		kernel:     processKernelOnly,
	})
}

type piProcessInspection struct {
	executable func(int) (string, error)
	args       func(int) ([]string, error)
	gone       func(int) bool
	kernel     func(int) (bool, error)
}

func scanPiProcesses(output string, collectorPID int, inspect piProcessInspection) ([]piProcess, error) {
	return scanProviderProcesses(output, collectorPID, launch.PiProvider, inspect)
}

func scanProviderProcesses(output string, collectorPID int, wantedProvider string, inspect piProcessInspection) ([]providerProcess, error) {
	var uncertainty error
	uncertain := func(err error) {
		if uncertainty == nil {
			uncertainty = err
		}
	}
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 1 {
			uncertain(fmt.Errorf("unreadable process row %q", line))
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil || pid <= 0 {
			uncertain(fmt.Errorf("unreadable process row %q", line))
			continue
		}
		if pid == collectorPID {
			continue
		}
		executable, err := inspect.executable(pid)
		if err != nil {
			if inspect.gone(pid) {
				continue
			}
			kernelOnly, kernelErr := inspect.kernel(pid)
			if kernelErr != nil {
				uncertain(fmt.Errorf("inspect process %d kernel identity: %w", pid, kernelErr))
				continue
			}
			if kernelOnly {
				continue
			}
			uncertain(fmt.Errorf("inspect process %d executable: %w", pid, err))
			continue
		}
		base := strings.TrimSuffix(strings.ToLower(filepath.Base(executable)), ".exe")
		if wantedProvider == launch.AgyProvider && base == "antigravity" {
			return []providerProcess{{PID: pid}}, nil
		}
		provider, err := launch.ManagedProvider(executable)
		if err != nil {
			uncertain(fmt.Errorf("identify process %d provider: %w", pid, err))
			continue
		}
		if provider == wantedProvider {
			return []providerProcess{{PID: pid}}, nil
		}
		if base != "node" && base != "nodejs" && base != "bun" && base != "deno" {
			continue
		}
		args, err := inspect.args(pid)
		if err != nil {
			if inspect.gone(pid) {
				continue
			}
			uncertain(fmt.Errorf("inspect interpreter process %d arguments: %w", pid, err))
			continue
		}
		entrypoint, ok := interpreterEntrypoint(base, args)
		if !ok {
			uncertain(fmt.Errorf("interpreter process %d entrypoint is ambiguous", pid))
			continue
		}
		provider, err = launch.ManagedProvider(entrypoint)
		if err != nil {
			uncertain(fmt.Errorf("identify interpreter process %d entrypoint provider: %w", pid, err))
			continue
		}
		if provider == wantedProvider {
			return []providerProcess{{PID: pid}}, nil
		}
		if provider != "" {
			continue
		}
		if provider != "" {
			continue
		}
		uncertain(fmt.Errorf("interpreter process %d provider identity is unknown", pid))
	}
	if uncertainty != nil {
		return nil, uncertainty
	}
	return nil, nil
}

func interpreterEntrypoint(runtime string, args []string) (string, bool) {
	if len(args) < 2 {
		return "", false
	}
	index := 1
	if runtime == "deno" {
		if args[1] != "run" || len(args) < 3 {
			return "", false
		}
		index = 2
	}
	entrypoint := args[index]
	if !filepath.IsAbs(entrypoint) || strings.HasPrefix(entrypoint, "-") {
		return "", false
	}
	return entrypoint, true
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
		var envelope struct {
			Type string
		}
		if json.Unmarshal(raw, &envelope) != nil || envelope.Type == "" {
			return empty, refuse(launch.NativeAdoptionSourceUnreadable, errors.New("malformed pi record envelope"))
		}
		if envelope.Type != "message" {
			continue
		}
		var row struct {
			Message struct {
				Role       string
				StopReason *string
			}
		}
		if json.Unmarshal(raw, &row) != nil || row.Message.Role == "" {
			return empty, refuse(launch.NativeAdoptionSourceUnreadable, errors.New("malformed pi message row"))
		}
		if row.Message.Role != "assistant" {
			continue
		}
		complete = row.Message.StopReason != nil && *row.Message.StopReason == "stop"
	}
	current, err := fsq.StableFileIdentity(path)
	if err != nil || current != identity {
		return empty, refuse(launch.NativeAdoptionSourceUnreadable, errors.New("pi transcript changed during inspection"))
	}
	empty.Identity, empty.Cwd, empty.Complete = identity, header.Cwd, complete
	return empty, nil
}

func readPiAdoptionLine(reader *bufio.Reader) ([]byte, error) {
	const maxLine = 16 << 20
	var line []byte
	for {
		fragment, err := reader.ReadSlice('\n')
		if len(line)+len(fragment) > maxLine {
			return nil, errors.New("pi transcript line exceeds 16 MiB")
		}
		line = append(line, fragment...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return bytes.TrimSuffix(line, []byte{'\n'}), err
	}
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
