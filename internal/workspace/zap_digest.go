// Code in this file is the shared worktree-content digest, used identically by
// destination prepare and by activation. It is cherry-picked verbatim from the
// activation work so both sides hash the same sidecar population; the activation
// change owns the canonical copy and this file is deduplicated when it lands.
package workspace

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"sort"
)

// Both prepare and activation use this algorithm; order in the manifest does
// not affect the identity, and duplicate or overlapping paths are refused.
func DigestWorktreeFiles(entry ZapWorktreeEntry) (string, error) {
	files := append([]ZapWorktreeFile(nil), entry.Files...)
	absent := append([]string(nil), entry.Absent...)
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	sort.Strings(absent)
	h := sha256.New()
	_, _ = io.WriteString(h, "amq-zap-worktree-content-v1\x00")
	previous := ""
	seen := map[string]bool{}
	write := func(value string) {
		_ = binary.Write(h, binary.BigEndian, uint32(len(value)))
		_, _ = io.WriteString(h, value)
	}
	for _, file := range files {
		if file.Path == "" || file.Path == previous || seen[file.Path] {
			return "", errors.New("worktree content paths are not unique")
		}
		previous = file.Path
		seen[file.Path] = true
		write(file.Path)
		switch file.Mode {
		case "100644", "100755":
			if file.Target != "" || file.Size < 0 || len(file.SHA256) != 64 {
				return "", errors.New("invalid regular-file sidecar identity")
			}
			_, _ = h.Write([]byte{1})
			write(file.Mode)
			_ = binary.Write(h, binary.BigEndian, uint64(file.Size))
			write(file.SHA256)
		case "120000":
			if file.SHA256 != "" || file.Size != 0 {
				return "", errors.New("invalid symlink sidecar identity")
			}
			_, _ = h.Write([]byte{2})
			write(file.Mode)
			write(file.Target)
		default:
			return "", errors.New("unsupported sidecar mode")
		}
	}
	previous = ""
	for _, path := range absent {
		if path == "" || path == previous || seen[path] {
			return "", errors.New("worktree content paths are not unique")
		}
		previous = path
		seen[path] = true
		write(path)
		_, _ = h.Write([]byte{3})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
