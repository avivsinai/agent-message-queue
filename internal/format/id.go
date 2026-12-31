package format

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func NewMessageID(now time.Time) (string, error) {
	stamp := now.UTC().Format(fsq.IDStampLayout)
	pid := os.Getpid()
	suffix, err := randSuffix(4)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s_pid%d_%s", stamp, pid, suffix), nil
}

func randSuffix(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return strings.ToLower(hex.EncodeToString(buf)), nil
}

// IsNativeMessageID reports whether id has the form NewMessageID writes:
// stamp_pid<digits>_<8 hex>.
func IsNativeMessageID(id string) bool {
	_, stamped := IDTime(id)
	_, rest, _ := strings.Cut(id, "_")
	rest, hasPID := strings.CutPrefix(rest, "pid")
	pid, suffix, _ := strings.Cut(rest, "_")
	return stamped && hasPID && pid != "" && strings.Trim(pid, "0123456789") == "" &&
		len(suffix) == 8 && strings.Trim(suffix, "0123456789abcdef") == ""
}

// IDTime is the creation time stamped at the start of a message id; see
// fsq.IDTime.
func IDTime(id string) (time.Time, bool) { return fsq.IDTime(id) }

// Temporary final cache timing probe; this draft closes after measurement.
