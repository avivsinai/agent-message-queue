package launch

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	BindingVersion     = 1
	ResourceSetVersion = 1
	bindingDirectory   = "meta/launch"
	bindingFilename    = "binding.json"
)

// BindingRecord is disposable runtime state. It never identifies an AMQ
// session and never grants authority to execute a plan.
type BindingRecord struct {
	BootID              string              `json:"boot_id,omitempty"`
	Version             int                 `json:"version"`
	Backend             string              `json:"backend"`
	HostIdentity        string              `json:"host_identity"`
	InstanceIdentity    string              `json:"instance_identity"`
	Profile             string              `json:"profile"`
	LaunchNonce         string              `json:"launch_nonce"`
	Revision            string              `json:"revision,omitempty"`
	Resources           ResourceIdentitySet `json:"resources"`
	Placement           PlacementPreview    `json:"placement,omitempty"`
	ConsultantHighWater int                 `json:"consultant_high_water,omitempty"`
	CallerContext       map[string]string   `json:"caller_context,omitempty"`
}

type ResourceIdentitySet struct {
	Version   int                `json:"version"`
	Resources []ResourceIdentity `json:"resources"`
}

// Closable reports whether amq launch close can act on this binding. Close
// refuses the commands backend and a binding without agent resources.
func (b BindingRecord) Closable() bool {
	if b.Backend == LauncherCommands {
		return false
	}
	for _, resource := range b.Resources.Resources {
		if resource.Agent != "" {
			return true
		}
	}
	return false
}

type ResourceIdentity struct {
	OpaqueID string `json:"opaque_id"`
	Agent    string `json:"agent,omitempty"`
}

func (record BindingRecord) Validate() error {
	if record.ConsultantHighWater < 0 {
		return fmt.Errorf("consultant high-water mark must not be negative")
	}
	if record.Version != BindingVersion {
		return fmt.Errorf("unsupported binding version %d", record.Version)
	}
	for name, value := range map[string]string{
		"backend": record.Backend, "host identity": record.HostIdentity,
		"instance identity": record.InstanceIdentity, "profile": record.Profile,
		"launch nonce": record.LaunchNonce,
	} {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%s is required", name)
		}
	}
	if record.Revision != "" && !validUUID(record.Revision) {
		return fmt.Errorf("invalid binding revision %q", record.Revision)
	}
	if record.Resources.Version != ResourceSetVersion {
		return fmt.Errorf("unsupported resource identity set version %d", record.Resources.Version)
	}
	seen := make(map[string]struct{}, len(record.Resources.Resources))
	for i, resource := range record.Resources.Resources {
		if strings.TrimSpace(resource.OpaqueID) == "" {
			return fmt.Errorf("resources[%d]: opaque identity is required", i)
		}
		if resource.Agent != "" {
			if err := fsq.ValidateHandle(resource.Agent); err != nil {
				return fmt.Errorf("resources[%d]: invalid agent association: %w", i, err)
			}
		}
		if _, ok := seen[resource.OpaqueID]; ok {
			return fmt.Errorf("duplicate resource identity %q", resource.OpaqueID)
		}
		seen[resource.OpaqueID] = struct{}{}
	}
	if pane := strings.TrimSpace(record.Placement.Effective.LauncherPane); pane != "" {
		owned := tmuxPaneResource(pane)
		if block, err := parseRexID(pane, "block"); err == nil {
			owned = rexBlockPrefix + block
		}
		if _, ok := seen[owned]; ok {
			return fmt.Errorf("launcher pane %q must not be an owned resource", pane)
		}
	}
	if err := ValidateCallerContext(record.CallerContext); err != nil {
		return err
	}
	return nil
}

// EffectiveGeneration returns the binding's CAS generation token: Revision when
// set, else LaunchNonce. A binding with no Revision produces today's exact
// LaunchNonce token unchanged.
func (record BindingRecord) EffectiveGeneration() string {
	if record.Revision != "" {
		return record.Revision
	}
	return record.LaunchNonce
}

// WriteBinding replaces the session binding. A live *Lease is required;
// there is no lease-free write path.
func WriteBinding(root *fsq.DeliveryRoot, lease *Lease, record BindingRecord) error {
	if err := lease.authorizeWrite(root); err != nil {
		return err
	}
	if err := record.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = root.WriteFileAtomic(bindingDirectory, bindingFilename, data, 0o600)
	return err
}

type bindingDecodeError struct{ err error }

func (err *bindingDecodeError) Error() string { return err.err.Error() }
func (err *bindingDecodeError) Unwrap() error { return err.err }

func LoadBinding(root *fsq.DeliveryRoot) (BindingRecord, error) {
	snapshot, err := readBindingAt(root, filepath.Join(bindingDirectory, bindingFilename))
	return snapshot.record, err
}

type bindingSnapshot struct {
	record BindingRecord
	info   os.FileInfo
	data   []byte
}

// An equivalent replacement still belongs to a different publication.
func (s bindingSnapshot) same(other bindingSnapshot) bool {
	if s.info == nil || other.info == nil {
		return s.info == nil && other.info == nil
	}
	return os.SameFile(s.info, other.info) && bytes.Equal(s.data, other.data)
}

func readCloseBinding(dir *fsq.DeliveryRoot) (bindingSnapshot, error) {
	if dir == nil {
		return bindingSnapshot{}, nil
	}
	snapshot, err := readBindingAt(dir, bindingFilename)
	if errors.Is(err, os.ErrNotExist) {
		return bindingSnapshot{}, nil
	}
	return snapshot, err
}

func readBindingAt(root *fsq.DeliveryRoot, name string) (bindingSnapshot, error) {
	if root == nil {
		return bindingSnapshot{}, fmt.Errorf("missing pinned session root")
	}
	file, info, err := root.OpenRegularNoFollow(name)
	if err != nil {
		return bindingSnapshot{}, err
	}
	defer func() { _ = file.Close() }()
	if info.Mode().Perm() != 0o600 {
		return bindingSnapshot{}, fmt.Errorf("binding permissions are %04o, want 0600", info.Mode().Perm())
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return bindingSnapshot{}, err
	}
	var record BindingRecord
	if err := decodeStrict(data, &record); err != nil {
		return bindingSnapshot{}, fmt.Errorf("decode launch binding: %w", &bindingDecodeError{err: err})
	}
	if err := record.Validate(); err != nil {
		return bindingSnapshot{}, err
	}
	return bindingSnapshot{record, info, data}, nil
}
