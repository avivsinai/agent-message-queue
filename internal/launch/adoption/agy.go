package adoption

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

const (
	AgyAdoptionRequiresPreviousBoot = "agy_adoption_requires_previous_boot"
	AgyAdoptionConversationInUse    = "agy_conversation_in_use"

	agyAdoptionMaxDBBytes        = 256 << 20
	agyAdoptionMaxMetadataBytes  = 1 << 20
	agyAdoptionMaxTranscriptSize = 64 << 20
	agyAdoptionMaxJSONOutput     = 2*agyAdoptionMaxMetadataBytes + 64<<10
	agyAdoptionSQLiteTimeout     = 10 * time.Second
	zeroUUID                     = "00000000-0000-0000-0000-000000000000"
)

type agyInspector struct {
	home      func() (string, error)
	bootTime  func() (time.Time, error)
	processes func(context.Context) ([]providerProcess, error)
}

// NewAgy supplies the previous-boot native conversation inspector for agy.
func NewAgy() launch.NativeConversationInspector { return &agyInspector{} }

func (i *agyInspector) InspectNativeConversation(ctx context.Context, request launch.NativeConversationInspection) error {
	if request.Conversation.Provider != launch.AgyProvider {
		return refuse(launch.NativeAdoptionUnsupported, fmt.Errorf("provider %q is not agy", request.Conversation.Provider))
	}
	if request.Root == nil || request.Handle == "" || request.ProjectRoot == "" || request.LaunchNonce == "" {
		return refuse(launch.NativeAdoptionSourceUnverified, errors.New("source inspection requires a pinned root, handle, project and generation"))
	}
	if !launch.AgyAdoptionVersionSupported(request.ProviderVersion) {
		return refuse(launch.NativeAdoptionSourceIncomplete, fmt.Errorf("agy native adoption requires version >= %s with verified workspace metadata", launch.AgyAdoptionVerifiedVersion))
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return refuse(launch.NativeAdoptionSourceUnverified, err)
	}
	appData, err := i.appDataDir(request.EnvOverlay)
	if err != nil {
		return err
	}
	dbPath := filepath.Join(appData, "conversations", request.Conversation.ID+".db")
	transcriptPath := harnessidentity.AgyTranscriptPath(appData, request.Conversation.ID)
	if transcriptPath == "" {
		return refuse(launch.NativeAdoptionSourceUnreadable, errors.New("invalid agy conversation transcript path"))
	}
	boot := i.bootTime
	if boot == nil {
		boot = launch.CurrentBootTime
	}
	bootAt, err := boot()
	if err != nil {
		return refuse(AgyAdoptionRequiresPreviousBoot, fmt.Errorf("read OS boot time: %w", err))
	}
	before, err := snapshotAgySources(dbPath, transcriptPath, bootAt)
	if err != nil {
		return err
	}
	if err := i.excludeLiveAgyProcesses(ctx); err != nil {
		return err
	}
	proof, err := readAgyConversationProof(ctx, dbPath, transcriptPath, request.Conversation.ID)
	if err != nil {
		return err
	}
	if err := matchWorkingDirectory(proof.Cwd, request); err != nil {
		return err
	}
	if err := checkAgySourceSnapshots(before, bootAt); err != nil {
		return err
	}
	if err := i.excludeLiveAgyProcesses(ctx); err != nil {
		return err
	}
	return checkAgySourceSnapshots(before, bootAt)
}

func (i *agyInspector) appDataDir(overlay map[string]string) (string, error) {
	home := i.home
	if home == nil {
		home = os.UserHomeDir
	}
	homePath, err := home()
	if err != nil || !filepath.IsAbs(homePath) {
		return "", refuse(launch.NativeAdoptionSourceUnreadable, fmt.Errorf("resolve agy home: %w", err))
	}
	dir, overridden := overlay["ANTIGRAVITY_APP_DATA_DIR"]
	if !overridden {
		dir = harness.AgyAppDataDir(homePath)
	} else if strings.TrimSpace(dir) == "" {
		dir = filepath.Join(homePath, ".gemini", "antigravity-cli")
	}
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return "", refuse(launch.NativeAdoptionSourceUnreadable, errors.New("agy app-data directory must be one clean absolute path"))
	}
	return dir, nil
}

func (i *agyInspector) excludeLiveAgyProcesses(ctx context.Context) error {
	list := i.processes
	if list == nil {
		list = func(ctx context.Context) ([]providerProcess, error) {
			return listProviderProcesses(ctx, launch.AgyProvider)
		}
	}
	processes, err := list(ctx)
	if err != nil {
		return refuse(launch.NativeAdoptionSourceUnverified, fmt.Errorf("enumerate live agy processes: %w", err))
	}
	if len(processes) != 0 {
		return refuse(AgyAdoptionConversationInUse, fmt.Errorf("agy process %d is running; stop every agy process and retry after the source conversation is proven previous-boot", processes[0].PID))
	}
	return nil
}

func snapshotAgySources(dbPath, transcriptPath string, bootAt time.Time) ([]agySourceSnapshot, error) {
	if _, err := os.Lstat(dbPath + "-journal"); err == nil {
		return nil, refuse(launch.NativeAdoptionSourceUnverified, errors.New("agy SQLite rollback journal exists; its transaction state is unresolved"))
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, refuse(launch.NativeAdoptionSourceUnverified, fmt.Errorf("inspect agy SQLite rollback journal: %w", err))
	}
	paths := []string{dbPath, transcriptPath, dbPath + "-wal"}
	result := make([]agySourceSnapshot, 0, len(paths))
	for _, path := range paths {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) && path == dbPath+"-wal" {
			continue
		}
		if err != nil {
			return nil, refuse(launch.NativeAdoptionSourceUnreadable, fmt.Errorf("stat agy source %s: %w", filepath.Base(path), err))
		}
		if !info.Mode().IsRegular() {
			return nil, refuse(launch.NativeAdoptionSourceUnreadable, fmt.Errorf("agy source %s is not a regular file", filepath.Base(path)))
		}
		identity, err := fsq.StableFileIdentityInfo(info)
		if err != nil {
			return nil, refuse(launch.NativeAdoptionSourceUnreadable, err)
		}
		if !info.ModTime().Before(bootAt) {
			return nil, refuse(AgyAdoptionRequiresPreviousBoot, fmt.Errorf("agy source %s was modified at %s, not before boot at %s", filepath.Base(path), info.ModTime(), bootAt))
		}
		result = append(result, agySourceSnapshot{path: path, identity: identity, size: info.Size(), modTime: info.ModTime()})
	}
	return result, nil
}

func checkAgySourceSnapshots(before []agySourceSnapshot, bootAt time.Time) error {
	if len(before) == 0 {
		return refuse(launch.NativeAdoptionSourceUnverified, errors.New("agy source snapshots are missing"))
	}
	dbPath, transcriptPath := before[0].path, before[1].path
	current, err := snapshotAgySources(dbPath, transcriptPath, bootAt)
	if err != nil {
		return err
	}
	if len(current) != len(before) {
		return refuse(launch.NativeAdoptionSourceUnverified, errors.New("agy SQLite WAL appeared or disappeared during inspection"))
	}
	for index := range before {
		if current[index].path != before[index].path {
			return refuse(launch.NativeAdoptionSourceUnverified, errors.New("agy source set changed during inspection"))
		}
		if err := checkAgySourceSnapshot(before[index]); err != nil {
			return refuse(launch.NativeAdoptionSourceUnverified, err)
		}
	}
	return nil
}

type agyConversationProof struct {
	Cwd      string
	Complete bool
}

type agySourceSnapshot struct {
	path     string
	identity string
	size     int64
	modTime  time.Time
}

// readAgyConversationProof reads provider files without opening the original
// SQLite DB. A private DB/WAL copy lets SQLite apply committed crash recovery
// without creating sidecars beside agy's files.
func readAgyConversationProof(ctx context.Context, dbPath, transcriptPath, nativeID string) (agyConversationProof, error) {
	metadata, err := readAgyMetadata(ctx, dbPath)
	if err != nil {
		return agyConversationProof{}, err
	}
	cwd, err := parseAgyWorkspaceMetadata(metadata, nativeID)
	if err != nil {
		return agyConversationProof{}, err
	}
	complete, err := readAgyTranscriptCompletion(ctx, transcriptPath)
	if err != nil {
		return agyConversationProof{}, err
	}
	return agyConversationProof{Cwd: cwd, Complete: complete}, nil
}

func readAgyMetadata(ctx context.Context, dbPath string) ([]byte, error) {
	sqlitePath, err := exec.LookPath("sqlite3")
	if err != nil {
		return nil, refuse(launch.NativeAdoptionSourceUnreadable, errors.New("sqlite3 is required on PATH for agy native adoption"))
	}
	tempDir, err := os.MkdirTemp("", "amq-agy-adoption-")
	if err != nil {
		return nil, refuse(launch.NativeAdoptionSourceUnreadable, err)
	}
	defer func() { _ = os.RemoveAll(tempDir) }()
	privateDB := filepath.Join(tempDir, filepath.Base(dbPath))
	snapshots, err := copyAgySQLiteSources(dbPath, privateDB)
	if err != nil {
		return nil, err
	}
	uri := (&url.URL{Scheme: "file", Path: privateDB, RawQuery: "mode=rw"}).String()
	queryCtx, cancel := context.WithTimeout(ctx, agyAdoptionSQLiteTimeout)
	defer cancel()
	cmd := exec.CommandContext(queryCtx, sqlitePath, "-batch", "-init", os.DevNull, "-json", "-cmd", ".timeout 500", uri,
		"SELECT hex(data) AS data FROM trajectory_metadata_blob WHERE id='main';")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &boundedAgyBuffer{buffer: &stdout, limit: agyAdoptionMaxJSONOutput}
	cmd.Stderr = &boundedAgyBuffer{buffer: &stderr, limit: 64 << 10}
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if len(detail) > 4<<10 {
			detail = detail[:4<<10]
		}
		if detail != "" {
			return nil, refuse(launch.NativeAdoptionSourceUnreadable, fmt.Errorf("read a private copy of agy conversation metadata: %w: %s", err, detail))
		}
		return nil, refuse(launch.NativeAdoptionSourceUnreadable, fmt.Errorf("read a private copy of agy conversation metadata: %w", err))
	}
	for _, snapshot := range snapshots {
		if err := checkAgySourceSnapshot(snapshot); err != nil {
			return nil, refuse(launch.NativeAdoptionSourceUnverified, fmt.Errorf("agy source changed during SQLite inspection: %w", err))
		}
	}
	var rows []struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &rows); err != nil || len(rows) != 1 || rows[0].Data == "" {
		return nil, refuse(launch.NativeAdoptionSourceUnreadable, errors.New("agy trajectory_metadata_blob must contain exactly one non-empty main row"))
	}
	metadata, err := hex.DecodeString(rows[0].Data)
	if err != nil || len(metadata) == 0 || len(metadata) > agyAdoptionMaxMetadataBytes {
		return nil, refuse(launch.NativeAdoptionSourceUnreadable, errors.New("agy conversation metadata is not one bounded protobuf blob"))
	}
	return metadata, nil
}

func copyAgySQLiteSources(sourceDB, privateDB string) ([]agySourceSnapshot, error) {
	sources := []struct {
		source string
		dest   string
	}{
		{source: sourceDB, dest: privateDB},
		{source: sourceDB + "-wal", dest: privateDB + "-wal"},
	}
	snapshots := make([]agySourceSnapshot, 0, len(sources))
	for _, source := range sources {
		snapshot, err := copyAgyRegularFile(source.source, source.dest)
		if errors.Is(err, os.ErrNotExist) && source.source != sourceDB {
			continue
		}
		if err != nil {
			return nil, refuse(launch.NativeAdoptionSourceUnreadable, fmt.Errorf("copy agy SQLite evidence: %w", err))
		}
		snapshots = append(snapshots, snapshot)
	}
	return snapshots, nil
}

func copyAgyRegularFile(source, dest string) (agySourceSnapshot, error) {
	file, info, err := fsq.OpenRegularNoFollowBounded(source, agyAdoptionMaxDBBytes)
	if err != nil {
		return agySourceSnapshot{}, err
	}
	identity, err := fsq.StableFileIdentityInfo(info)
	if err != nil {
		_ = file.Close()
		return agySourceSnapshot{}, err
	}
	snapshot := agySourceSnapshot{path: source, identity: identity, size: info.Size(), modTime: info.ModTime()}
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		_ = file.Close()
		return agySourceSnapshot{}, err
	}
	written, copyErr := io.Copy(out, io.LimitReader(file, agyAdoptionMaxDBBytes+1))
	if written > agyAdoptionMaxDBBytes && copyErr == nil {
		copyErr = errors.New("agy evidence grew beyond its size bound")
	}
	syncErr := out.Sync()
	closeOutErr := out.Close()
	closeInErr := file.Close()
	if copyErr != nil || syncErr != nil || closeOutErr != nil || closeInErr != nil {
		return agySourceSnapshot{}, errors.New("private agy evidence copy failed")
	}
	if err := checkAgySourceSnapshot(snapshot); err != nil {
		return agySourceSnapshot{}, err
	}
	return snapshot, nil
}

func checkAgySourceSnapshot(snapshot agySourceSnapshot) error {
	info, err := os.Lstat(snapshot.path)
	if err != nil {
		return err
	}
	identity, err := fsq.StableFileIdentityInfo(info)
	if err != nil {
		return err
	}
	if identity != snapshot.identity || info.Size() != snapshot.size || !info.ModTime().Equal(snapshot.modTime) {
		return errors.New("file identity, size, or modification time changed")
	}
	return nil
}

type boundedAgyBuffer struct {
	buffer *bytes.Buffer
	limit  int
}

func (b *boundedAgyBuffer) Write(p []byte) (int, error) {
	if b.buffer.Len()+len(p) > b.limit {
		return 0, errors.New("bounded agy inspector output exceeded")
	}
	return b.buffer.Write(p)
}

func parseAgyWorkspaceMetadata(data []byte, nativeID string) (string, error) {
	if !harnessidentity.ValidAgyConversationID(nativeID) {
		return "", refuse(launch.NativeAdoptionInvalidID, errors.New("invalid agy conversation UUID"))
	}
	type workspaceRow struct {
		primary   string
		secondary *string
	}
	var rows []workspaceRow
	var workspaceFields []string
	var linked []string
	err := walkAgyProtobuf(data, func(field int, wire int, value []byte) error {
		switch field {
		case 1:
			if wire != 2 {
				return errors.New("agy metadata workspace field is not a message")
			}
			var row workspaceRow
			if err := walkAgyProtobuf(value, func(nestedField int, nestedWire int, nestedValue []byte) error {
				if nestedWire != 2 {
					return nil
				}
				switch nestedField {
				case 1:
					if row.primary != "" {
						return errors.New("agy metadata has a duplicate primary workspace field")
					}
					row.primary = string(nestedValue)
				case 2:
					if row.secondary != nil {
						return errors.New("agy metadata has a duplicate secondary workspace field")
					}
					secondary := string(nestedValue)
					row.secondary = &secondary
				}
				return nil
			}); err != nil {
				return err
			}
			if row.primary == "" {
				return errors.New("agy metadata needs a primary workspace field")
			}
			if row.secondary != nil && *row.secondary != row.primary {
				return refuse(launch.NativeAdoptionCwdMismatch, errors.New("agy primary workspace fields differ"))
			}
			rows = append(rows, row)
		case 5, 6:
			if wire != 2 {
				return errors.New("agy parent/root link is not a string")
			}
			linked = append(linked, string(value))
		case 7:
			if wire != 2 {
				return errors.New("agy secondary workspace field is not a string")
			}
			workspaceFields = append(workspaceFields, string(value))
		}
		return nil
	})
	if err != nil {
		var refusal *launch.NativeConversationRefusalError
		if errors.As(err, &refusal) {
			return "", err
		}
		return "", refuse(launch.NativeAdoptionSourceUnreadable, errors.New("invalid agy workspace protobuf metadata"))
	}
	if len(rows) == 0 || len(rows) != len(workspaceFields) {
		return "", refuse(launch.NativeAdoptionSourceUnreadable, errors.New("invalid agy workspace protobuf metadata"))
	}
	var primary []string
	for index, row := range rows {
		if row.primary != workspaceFields[index] {
			return "", refuse(launch.NativeAdoptionCwdMismatch, errors.New("agy conversation names more than one workspace"))
		}
		primary = append(primary, row.primary)
	}
	for _, link := range linked {
		if link == "" || link == zeroUUID || link == nativeID {
			continue
		}
		if harnessidentity.ValidAgyConversationID(link) {
			return "", refuse(launch.NativeAdoptionSourceIncomplete, errors.New("agy subagent or parent-linked conversations cannot be adopted"))
		}
		return "", refuse(launch.NativeAdoptionSourceUnreadable, errors.New("invalid agy parent/root conversation link"))
	}
	cwd := ""
	for _, rawURI := range primary {
		path, err := parseAgyWorkspaceURI(rawURI)
		if err != nil {
			return "", refuse(launch.NativeAdoptionSourceUnreadable, err)
		}
		if cwd == "" {
			cwd = path
			continue
		}
		if path != cwd {
			return "", refuse(launch.NativeAdoptionCwdMismatch, errors.New("agy conversation names more than one workspace"))
		}
	}
	return cwd, nil
}

func parseAgyWorkspaceURI(raw string) (string, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "file" || parsed.Opaque != "" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.User != nil ||
		(parsed.Host != "" && parsed.Host != "localhost") || !filepath.IsAbs(parsed.Path) {
		return "", errors.New("agy workspace metadata is not an absolute file URI")
	}
	path, err := url.PathUnescape(parsed.EscapedPath())
	if err != nil || !filepath.IsAbs(path) {
		return "", errors.New("agy workspace URI has an invalid escaped path")
	}
	return filepath.Clean(path), nil
}

func walkAgyProtobuf(data []byte, visit func(field int, wire int, value []byte) error) error {
	for len(data) > 0 {
		key, n, err := readAgyVarint(data)
		if err != nil || key>>3 == 0 {
			return errors.New("invalid agy protobuf field key")
		}
		data = data[n:]
		field, wire := int(key>>3), int(key&7)
		var value []byte
		switch wire {
		case 0:
			_, n, err = readAgyVarint(data)
			if err != nil {
				return err
			}
			data = data[n:]
		case 1:
			if len(data) < 8 {
				return errors.New("truncated agy protobuf fixed64 field")
			}
			data = data[8:]
		case 2:
			length, size, err := readAgyVarint(data)
			if err != nil || length > uint64(len(data)-size) {
				return errors.New("truncated agy protobuf bytes field")
			}
			data = data[size:]
			value = data[:int(length)]
			data = data[int(length):]
		case 5:
			if len(data) < 4 {
				return errors.New("truncated agy protobuf fixed32 field")
			}
			data = data[4:]
		default:
			return errors.New("unsupported agy protobuf wire type")
		}
		if err := visit(field, wire, value); err != nil {
			return err
		}
	}
	return nil
}

func readAgyVarint(data []byte) (uint64, int, error) {
	var value uint64
	for index := 0; index < len(data) && index < 10; index++ {
		current := data[index]
		if index == 9 && current > 1 {
			return 0, 0, errors.New("agy protobuf varint overflow")
		}
		value |= uint64(current&0x7f) << (7 * index)
		if current < 0x80 {
			return value, index + 1, nil
		}
	}
	return 0, 0, errors.New("truncated agy protobuf varint")
}

func readAgyTranscriptCompletion(ctx context.Context, path string) (bool, error) {
	file, info, err := fsq.OpenRegularNoFollowBounded(path, agyAdoptionMaxTranscriptSize)
	if err != nil {
		return false, refuse(launch.NativeAdoptionSourceUnreadable, err)
	}
	identity, err := fsq.StableFileIdentityInfo(info)
	if err != nil {
		_ = file.Close()
		return false, refuse(launch.NativeAdoptionSourceUnreadable, err)
	}
	reader := bufio.NewReaderSize(file, 64<<10)
	rows := 0
	complete := false
	for {
		if err := ctx.Err(); err != nil {
			_ = file.Close()
			return false, refuse(launch.NativeAdoptionSourceUnverified, err)
		}
		line, readErr := readPiAdoptionLine(reader)
		if errors.Is(readErr, io.EOF) {
			if len(line) != 0 {
				_ = file.Close()
				return false, refuse(launch.NativeAdoptionSourceIncomplete, errors.New("agy transcript ends with an unterminated row"))
			}
			break
		}
		if readErr != nil {
			_ = file.Close()
			return false, refuse(launch.NativeAdoptionSourceUnreadable, readErr)
		}
		var row struct {
			Source string `json:"source"`
			Type   string `json:"type"`
			Status string `json:"status"`
		}
		if json.Unmarshal(line, &row) != nil || row.Source == "" || row.Type == "" || row.Status == "" {
			_ = file.Close()
			return false, refuse(launch.NativeAdoptionSourceUnreadable, errors.New("malformed agy transcript row"))
		}
		rows++
		complete = row.Source == "MODEL" && (row.Type == "PLANNER_RESPONSE" || row.Type == "GENERIC") && row.Status == "DONE"
	}
	if err := file.Close(); err != nil {
		return false, refuse(launch.NativeAdoptionSourceUnreadable, err)
	}
	current, err := fsq.StableFileIdentity(path)
	if err != nil || current != identity {
		return false, refuse(launch.NativeAdoptionSourceUnverified, errors.New("agy transcript changed during inspection"))
	}
	if rows == 0 || !complete {
		return false, refuse(launch.NativeAdoptionSourceIncomplete, errors.New("agy transcript does not end with a completed MODEL / PLANNER_RESPONSE or GENERIC / DONE turn"))
	}
	return true, nil
}
