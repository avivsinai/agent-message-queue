package fsq

import (
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	atomicTempMarker      = ".tmp-"
	atomicTempRandomBytes = 6
	// A file name holds at most 255 bytes. The staging name adds a dot, the
	// marker, a 19-digit clock, a process id of up to 10 digits and the random
	// part to the final name.
	maxAtomicTempBase = 255 - len(".") - len(atomicTempMarker) - 19 - len("-") - 10 - len("-") - 2*atomicTempRandomBytes
)

// AtomicTempName returns a private staging name for one write of filename. The
// clock alone repeats when two writers start within its resolution, so the
// name also holds the process id and a random part. Every writer that creates
// its staging file exclusively takes the name from here, and
// IsAtomicWriteTempName recognizes it.
func AtomicTempName(filename string) (string, error) {
	var b [atomicTempRandomBytes]byte
	if _, err := readRandom(b[:]); err != nil {
		return "", fmt.Errorf("generate unique tmp name: %w", err)
	}
	return fmt.Sprintf("%s%d-%d-%s", atomicTempPrefix(filename), time.Now().UnixNano(), os.Getpid(), hex.EncodeToString(b[:])), nil
}

func atomicTempPath(dir, filename string) (string, error) {
	name, err := AtomicTempName(filename)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name), nil
}

// atomicTempPrefix shortens a long final name, so that each name a directory
// can hold also has a staging name it can hold.
func atomicTempPrefix(filename string) string {
	if len(filename) > maxAtomicTempBase {
		cut := maxAtomicTempBase
		for cut > 0 && !utf8.RuneStart(filename[cut]) {
			cut--
		}
		filename = filename[:cut]
	}
	return "." + filename + atomicTempMarker
}

// IsAtomicWriteTempName reports a private staging name for finalName: the form
// of AtomicTempName, or the clock-only form of an older release, which can
// still write to the same queue or have left a file there after a crash.
func IsAtomicWriteTempName(name, finalName string) bool {
	if clock, ok := strings.CutPrefix(name, "."+finalName+atomicTempMarker); ok && isDigits(clock) {
		return true
	}
	suffix, ok := strings.CutPrefix(name, atomicTempPrefix(finalName))
	if !ok {
		return false
	}
	parts := strings.Split(suffix, "-")
	return len(parts) == 3 && isDigits(parts[0]) && isDigits(parts[1]) &&
		len(parts[2]) == 2*atomicTempRandomBytes && strings.Trim(parts[2], "0123456789abcdef") == ""
}

func isDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}
