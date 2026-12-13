package zapgate

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	ReasonStaged = "staged"
	StageFile    = "offline.tar"
	journal      = "offline.json"
	Importing    = "importing"
	Complete     = "complete"
	Discarding   = "discarding"
)

// Stage is local intent. Neither the gate nor the destination identity comes from an archive.
type Stage struct {
	Scratch     string `json:"scratch,omitempty"`
	Env         string `json:"env"`
	Incarnation string `json:"incarnation"`
	Digest      string `json:"digest"`
	State       string `json:"state"`
}

var errInconsistent = errors.New("UNSETTLED_STATE: offline journal, gate or file mismatch; inspect the slot before continuing")

func requireNoStage(m Marker) error {
	for _, name := range []string{journal, StageFile} {
		if _, err := os.Lstat(filepath.Join(m.Control, name)); !os.IsNotExist(err) {
			return fmt.Errorf("UNSETTLED_STATE: inspect status and finish or discard the offline stage first")
		}
	}
	return nil
}

func ReadStage(m Marker, g Gate) (*Stage, error) {
	info, err := os.Lstat(filepath.Join(m.Control, StageFile))
	exists := err == nil
	if exists && (!info.Mode().IsRegular() || info.Mode().Perm() != 0600) || err != nil && !os.IsNotExist(err) {
		return nil, errInconsistent
	}
	path := filepath.Join(m.Control, journal)
	info, err = os.Lstat(path)
	if os.IsNotExist(err) && !exists && g.Reason != ReasonStaged {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 || info.Mode().Perm() != 0600 {
		return nil, errInconsistent
	}
	var s Stage
	data, err := fsq.ReadRegularNoFollowBounded(path, 4096)
	if err != nil || format.RejectDuplicateJSONKeysFold(data, "") != nil || json.Unmarshal(data, &s) != nil || s.Env != m.Env || s.Incarnation != m.Incarnation || g.State != StateClosed ||
		(g.Reason != ReasonStaged && g.Reason != ReasonManualPause) {
		return nil, errInconsistent
	}
	if hash, err := hex.DecodeString(s.Digest); err != nil || len(hash) != 32 || strings.ToLower(s.Digest) != s.Digest {
		return nil, errInconsistent
	}
	if exists && g.Reason != ReasonStaged {
		return nil, errInconsistent
	}
	if token, err := hex.DecodeString(strings.TrimPrefix(s.Scratch, ".zap-import-")); s.Scratch != "" && (err != nil || len(token) != 16 || ".zap-import-"+hex.EncodeToString(token) != s.Scratch || s.State == Complete) {
		return nil, errInconsistent
	}
	switch s.State {
	case Complete:
		if !exists {
			return nil, errInconsistent
		}
	case Importing, Discarding:
	default:
		return nil, errInconsistent
	}
	return &s, nil
}

// SetStage records intent or completion while the caller holds WithClosedFamily.
func SetStage(c *fsq.DeliveryRoot, s Stage) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = c.WriteFileAtomic(".", journal, data, 0600)
	return err
}

func SetClosedReason(c *fsq.DeliveryRoot, g Gate, reason string) error {
	if g.Reason == reason {
		return nil
	}
	g.Generation++
	g.Reason = reason
	data, err := json.Marshal(g)
	if err != nil {
		return err
	}
	_, err = c.WriteFileAtomic(".", GateName, data, 0600)
	return err
}

// ReopenFromTransferFence requires a durable terminal record under control.lock.
func ReopenFromTransferFence(c *fsq.DeliveryRoot, g Gate) error {
	if g.Reason != ReasonTransferFence || (g.State != StateClosing && g.State != StateClosed) || g.Generation == ^uint64(0) {
		return ErrClosed
	}
	g.State, g.Reason = StateOpen, ""
	g.Generation++
	data, err := json.Marshal(g)
	if err != nil {
		return err
	}
	_, err = c.WriteFileAtomic(".", GateName, data, 0600)
	return err
}

func ClearStage(c *fsq.DeliveryRoot) error {
	if err := c.Remove(journal); err != nil {
		return err
	}
	return c.SyncDir(".")
}
