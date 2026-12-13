package board

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// ServeRecord is the local discovery record of a running board serve.
// ProcessStart and WriteToken appear only in the sealed per-process record.
type ServeRecord struct {
	URL          string    `json:"url"`
	Token        string    `json:"token"`
	PID          int       `json:"pid"`
	StartedAt    time.Time `json:"started_at"`
	ProcessStart string    `json:"process_start,omitempty"`
	WriteToken   string    `json:"write_token,omitempty"`
	StoreDigest  string    `json:"store_digest,omitempty"`
}

// ReadServeRecord reads one record file. Missing, unreadable and malformed
// records all have no discovery value.
func ReadServeRecord(path string) (ServeRecord, bool) {
	data, err := os.ReadFile(path)
	var record ServeRecord
	return record, err == nil && json.Unmarshal(data, &record) == nil
}

// StoreDigest binds a serve or publisher to one resolved board store.
func StoreDigest(storeDir string) string {
	sum := sha256.Sum256([]byte(storeDir))
	return hex.EncodeToString(sum[:])
}

// StoreDigestForBase resolves the same canonical store path as NewStore.
func StoreDigestForBase(baseRoot string) (string, error) {
	real, err := filepath.EvalSymlinks(baseRoot)
	if err != nil {
		return "", err
	}
	real, err = filepath.Abs(real)
	if err != nil {
		return "", err
	}
	return StoreDigest(filepath.Join(real, "extensions", "board")), nil
}
