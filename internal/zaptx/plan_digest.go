// Code in this file is the shared portable-entry digest, used identically by
// destination prepare and by activation. It is cherry-picked verbatim from the
// activation work so prepare and activation hash the same bytes; the activation
// change owns the canonical copy and this file is deduplicated when it lands.
package zaptx

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// DigestPlanPath hashes one portable root entry through the pinned delivery root.
// Prepare and activation use this same algorithm for prior and final identities.
func DigestPlanPath(r *fsq.DeliveryRoot, name string) (string, error) {
	if name == "" {
		return planAbsent, nil
	}
	info, err := r.Lstat(name)
	if os.IsNotExist(err) {
		return planAbsent, nil
	}
	if err != nil {
		return "", err
	}
	h := sha256.New()
	if err := digestPlanNode(r, name, "", info, h); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func digestPlanNode(r *fsq.DeliveryRoot, name, relative string, info os.FileInfo, h io.Writer) error {
	var kind byte
	switch {
	case info.IsDir():
		kind = 1
	case info.Mode().IsRegular():
		kind = 2
	default:
		return errors.New("portable entry contains a non-regular file")
	}
	if err := binary.Write(h, binary.BigEndian, uint32(len(relative))); err != nil {
		return err
	}
	if _, err := io.WriteString(h, relative); err != nil {
		return err
	}
	if _, err := h.Write([]byte{kind}); err != nil {
		return err
	}
	if err := binary.Write(h, binary.BigEndian, uint32(info.Mode().Perm())); err != nil {
		return err
	}
	if kind == 2 {
		file, _, err := r.OpenRegularNoFollow(name)
		if err != nil {
			return err
		}
		defer func() { _ = file.Close() }()
		if err := binary.Write(h, binary.BigEndian, uint64(info.Size())); err != nil {
			return err
		}
		if _, err := io.Copy(h, file); err != nil {
			return err
		}
		return nil
	}
	children, err := r.ReadDir(name)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(children))
	for _, child := range children {
		names = append(names, child.Name())
	}
	sort.Strings(names)
	for _, child := range names {
		childName := filepath.Join(name, child)
		childRelative := child
		if relative != "" {
			childRelative = relative + "/" + child
		}
		info, err := r.Lstat(childName)
		if err != nil {
			return err
		}
		if err := digestPlanNode(r, childName, childRelative, info, h); err != nil {
			return err
		}
	}
	return nil
}
