package fsq

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/zapfence"
)

// StateFile describes one durable file in a batch.
type StateFile struct {
	Name string
	Data []byte
	Perm os.FileMode
}

// StateBatchPathError rejects a path reserved for an independently guarded
// single-file write. Content-addressed batches never disable the fence guard.
type StateBatchPathError struct {
	Name string
}

func (e *StateBatchPathError) Error() string {
	return fmt.Sprintf("state batch contains exempt path %q", e.Name)
}

// WriteStateFiles writes independent files in one directory through one pinned
// root. Stage one file with a full flush, or stage several files with plain
// fsync and one Darwin-only pre-publish barrier, rename in order, then sync
// the parent once. A rename failure before any final name is published is a
// plain error. A later rename or directory-sync failure reports
// CommittedDurabilityError. A final name never points at data that is not
// durable. Readers see only whole files.
func WriteStateFiles(root string, files []StateFile) error {
	if len(files) == 0 {
		return nil
	}
	dir, _ := filepath.Split(files[0].Name)
	dir = filepath.Clean(dir)
	for _, file := range files {
		fileDir, fileName := filepath.Split(file.Name)
		if !filepath.IsLocal(file.Name) || fileName == "." || fileName == ".." || fileName != filepath.Base(file.Name) {
			return fmt.Errorf("state file %q has no local final name", file.Name)
		}
		if filepath.Clean(fileDir) != dir {
			return fmt.Errorf("state batch spans directories %q and %q", dir, filepath.Clean(fileDir))
		}
		if exemptStatePath(filepath.Clean(fileDir), fileName) {
			return &StateBatchPathError{Name: file.Name}
		}
	}
	return withStateDir(root, files[0].Name, func(r *DeliveryRoot, dir, name string) error {
		staged := make([]string, len(files))
		published := make([]bool, len(files))
		cleanupStaged := func(primary error) error {
			for i := range files {
				if staged[i] == "" || published[i] {
					continue
				}
				primary = r.cleanupTemp(filepath.Join(dir, staged[i]), primary)
			}
			return primary
		}
		stageFlush := func(file *os.File) error {
			if stateBatchFileSyncForTest != nil {
				return stateBatchFileSyncForTest(file)
			}
			return syncFile(file)
		}
		if len(files) > 1 {
			stageFlush = flushStateBatchFile
		}
		for i, file := range files {
			_, fileName := filepath.Split(file.Name)
			tmpName, err := r.writeStateBatchFile(dir, fileName, file.Perm, func(w io.Writer) error {
				return writeAll(w, file.Data)
			}, stageFlush)
			staged[i] = tmpName
			if err != nil {
				return cleanupStaged(err)
			}
		}
		// One file needs no additional barrier: its staging sync is a full flush.
		// Larger Darwin batches need one full-flush barrier after plain fsync.
		if len(files) > 1 {
			if err := r.syncStateBatchBarrier(dir); err != nil {
				if !isStateBatchBarrierUnsupported(err) {
					return cleanupStaged(err)
				}
				for i := range staged {
					if err := r.fullFlushStateBatchFile(filepath.Join(dir, staged[i])); err != nil {
						return cleanupStaged(err)
					}
				}
			}
		}
		var writeErr error
		for i, file := range files {
			_, fileName := filepath.Split(file.Name)
			if err := r.root.Rename(filepath.Join(dir, staged[i]), filepath.Join(dir, fileName)); err != nil {
				writeErr = err
				break
			}
			published[i] = true
		}
		syncErr := r.syncDir(dir)
		committedPath := r.displayPath(dir)
		if writeErr != nil {
			writeErr = cleanupStaged(writeErr)
			if slices.Contains(published, true) {
				return &CommittedDurabilityError{FinalPath: committedPath, Err: errors.Join(writeErr, syncErr)}
			}
			return errors.Join(writeErr, syncErr)
		}
		if syncErr != nil {
			return &CommittedDurabilityError{FinalPath: committedPath, Err: syncErr}
		}
		return nil
	})
}

// WriteStateFile atomically replaces root/rel with data. root is the trust
// anchor: it is created 0700 when missing, and links in its own path are the
// caller's choice. Every directory below root is checked without following a
// symlink and created 0700 when missing, so a planted link cannot redirect the
// write; a directory it creates is synced into its parent. rel must be local.
func WriteStateFile(root, rel string, data []byte, perm os.FileMode) (string, error) {
	var path string
	err := withStateDir(root, rel, func(r *DeliveryRoot, dir, name string) (err error) {
		path, err = r.WriteFileAtomic(dir, name, data, perm)
		return err
	})
	return path, err
}

// WriteStateFileStream atomically streams a durable state file at root/rel
// through a no-follow capability rooted at root without buffering the full file.
func WriteStateFileStream(root, rel string, perm os.FileMode, write func(io.Writer) error) (string, error) {
	var path string
	err := withStateDir(root, rel, func(r *DeliveryRoot, dir, name string) (err error) {
		path, err = r.WriteFileAtomicStream(dir, name, perm, write)
		return err
	})
	return path, err
}

// WriteStateFileUnsynced is WriteStateFile for a file whose loss its reader
// tolerates: the rename keeps every read whole, but the file is not synced,
// so an OS crash may leave the previous content, an empty file or none.
func WriteStateFileUnsynced(root, rel string, data []byte, perm os.FileMode) error {
	return withStateDir(root, rel, func(r *DeliveryRoot, dir, name string) error {
		return r.WriteHeartbeatFile(dir, name, data, perm)
	})
}

// Presence and its lock describe the local seat. Only the two exact
// agent paths are local, even when a portable file has the same basename.
func exemptStatePath(dir, name string) bool {
	if name != "presence.json" && name != ".presence.lock" {
		return false
	}
	handle := filepath.Base(dir)
	return dir == filepath.Join("agents", handle) && ValidateHandle(handle) == nil
}

func guardStateFile(root, base, dir, name string) (func(), error) {
	if base == root && exemptStatePath(dir, name) {
		return func() {}, nil
	}
	return zapfence.Guard(root)
}

// withStateDir opens root, creates the directories of rel below it without
// following a symlink, and calls write with the directory and file name.
func withStateDir(root, rel string, write func(r *DeliveryRoot, dir, name string) error) error {
	dir, name := filepath.Split(rel)
	dir = filepath.Clean(dir)
	release, guardErr := guardStateFile(root, root, dir, name)
	if guardErr != nil {
		return guardErr
	}
	defer release()
	if !filepath.IsLocal(rel) {
		return fmt.Errorf("state file %q is not a local path below %s", rel, root)
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	identity, err := SnapshotDeliveryRoot(root)
	if err != nil {
		return err
	}
	r, err := OpenDeliveryRoot(root, identity)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	// The no-follow walk is the guard: WriteFileAtomic's own MkdirAll
	// follows links that stay inside the root.
	if err := r.mkdirAllNoFollow(dir); err != nil {
		return err
	}
	return write(r, dir, name)
}

// mkdirAllNoFollow creates each missing component of the root-relative dir at
// 0700 and refuses any component that is a symlink or not a directory. A
// component it creates is durable before the next one is made: its parent,
// which owns its entry, is synced.
func (r *DeliveryRoot) mkdirAllNoFollow(dir string) error {
	if dir == "." {
		return nil
	}
	parent, current := ".", ""
	for _, part := range strings.Split(dir, string(filepath.Separator)) {
		current = filepath.Join(current, part)
		info, err := r.root.Lstat(current)
		if errors.Is(err, fs.ErrNotExist) {
			err = r.root.Mkdir(current, 0o700)
			if err == nil {
				if err := r.syncDir(parent); err != nil {
					return fmt.Errorf("sync %s after creating %s: %w", r.displayPath(parent), r.displayPath(current), err)
				}
			} else if !errors.Is(err, fs.ErrExist) {
				return err
			}
			info, err = r.root.Lstat(current)
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return &PathSymlinkError{Path: r.displayPath(current)}
		}
		if !info.IsDir() {
			return fmt.Errorf("state path %s exists and is not a directory", r.displayPath(current))
		}
		parent = current
	}
	return nil
}

// WriteFileAtomicFollowLinks writes data to a temporary file in dir and
// renames it into place. It resolves dir through the ambient namespace and
// follows every symlink in it; state below a known root uses WriteStateFile.
func WriteFileAtomicFollowLinks(dir, filename string, data []byte, perm os.FileMode) (string, error) {
	return WriteFileAtomicFollowLinksChecked(dir, filename, data, perm, nil)
}

// WriteFileAtomicFollowLinksChecked runs beforeRename after the temporary file
// is durable and immediately before replacement. A refused check removes the
// temporary file and leaves the destination untouched.
func WriteFileAtomicFollowLinksChecked(dir, filename string, data []byte, perm os.FileMode, beforeRename func(tmpPath string) error) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	tmpName := fmt.Sprintf(".%s.tmp-%d", filename, time.Now().UnixNano())
	tmpPath := filepath.Join(dir, tmpName)
	finalPath := filepath.Join(dir, filename)

	if err := writeAndSync(tmpPath, data, perm); err != nil {
		return "", err
	}
	if err := SyncDir(dir); err != nil {
		return "", cleanupTemp(tmpPath, err)
	}
	if beforeRename != nil {
		if err := beforeRename(tmpPath); err != nil {
			return "", cleanupTemp(tmpPath, err)
		}
	}
	if err := replaceFile(tmpPath, finalPath); err != nil {
		return "", cleanupTemp(tmpPath, err)
	}
	if err := SyncDir(dir); err != nil {
		return "", err
	}
	return finalPath, nil
}

func writeAndSync(path string, data []byte, perm os.FileMode) (err error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := file.Close(); cerr != nil && err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(path)
		}
	}()
	if err = writeAllAndSync(file, data); err != nil {
		return err
	}
	return nil
}

type writeSyncer interface {
	Write([]byte) (int, error)
	Sync() error
}

func writeAllAndSync(file writeSyncer, data []byte) error {
	n, err := file.Write(data)
	if err != nil {
		return err
	}
	if n != len(data) {
		return io.ErrShortWrite
	}
	return syncFile(file)
}

// syncFile fsyncs file's contents. Every file-content sync in this package
// goes through it, so the package file-sync fault reaches all of them;
// directory syncs have their own fault.
func syncFile(file interface{ Sync() error }) error {
	if packageFileSyncFaultForTest != nil {
		return packageFileSyncFaultForTest()
	}
	return file.Sync()
}

func cleanupTemp(path string, primary error) error {
	if primary == nil {
		return nil
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("%w (cleanup: %v)", primary, err)
	}
	return primary
}
