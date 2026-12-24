package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
)

type rootResult struct {
	State  string `json:"state"`
	Digest string `json:"digest,omitempty"`
}

func rootError(err error, jsonOut bool) int {
	var active *zapgate.WritersActiveError
	if errors.As(err, &active) && remoteWriterActive(active.Root) {
		if active.Name != "" {
			active.Name += ", "
		}
		active.Name += "amq-remote up"
	}
	code := 6
	if errors.Is(err, zapgate.ErrNotFamilyBase) || errors.Is(err, zapgate.ErrMissingIdentity) {
		code = 2
	}
	var ioErr *os.PathError
	if errors.As(err, &ioErr) && !errors.Is(err, os.ErrExist) && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, os.ErrPermission) {
		code = 1
	}
	return reportRootError(err, code, jsonOut)
}

func reportRootError(err error, code int, jsonOut bool) int {
	if jsonOut {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"error": err.Error(), "exit": code})
	} else {
		fmt.Fprintln(os.Stderr, err)
	}
	return code
}

func runRoot(args []string) int {
	var rest []string
	jsonOut := false
	for _, a := range args {
		if a == "--json" {
			jsonOut = true
		} else {
			rest = append(rest, a)
		}
	}
	usage := func() int {
		return reportRootError(errors.New("expected root export|import --root B FILE or root discard --root B --digest HASH"), 2, jsonOut)
	}
	if len(rest) == 0 {
		return usage()
	}
	op := rest[0]
	f := flag.NewFlagSet(op, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	root := zapRootFlag(f)
	var digest string
	if op == "discard" {
		f.StringVar(&digest, "digest", "", "manifest SHA-256")
	}
	if f.Parse(rest[1:]) != nil || *root == "" {
		return usage()
	}
	switch op {
	case "export", "import":
		if f.NArg() != 1 || f.Arg(0) == "" {
			return usage()
		}
	case "discard":
		if raw, err := hex.DecodeString(digest); err != nil || len(raw) != 32 || strings.ToLower(digest) != digest || f.NArg() != 0 {
			return usage()
		}
	default:
		return usage()
	}
	result, err := offline(op, *root, f.Arg(0), digest)
	if err != nil {
		return rootError(err, jsonOut)
	}
	if jsonOut {
		if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
			return 1
		}
	} else {
		fmt.Println(result.State, result.Digest)
	}
	return 0
}

func outside(b, c *fsq.DeliveryRoot, file string) (string, error) {
	parent, err := filepath.EvalSymlinks(filepath.Dir(file))
	if err != nil {
		return "", err
	}
	parent, err = filepath.Abs(parent)
	if err != nil {
		return "", err
	}
	if err := zapgate.CheckOutside(parent, b.FileInfo(), c.FileInfo()); err != nil {
		return "", err
	}
	leaf := filepath.Base(file)
	if leaf == "." || leaf == ".." || leaf == string(filepath.Separator) {
		return "", unsupported(leaf)
	}
	return filepath.Join(parent, leaf), nil
}

func offline(op, root, file, digest string) (result rootResult, err error) {
	base, resumable := root, false
	err = zapgate.WithClosedFamily(root, func(b, c *fsq.DeliveryRoot, m zapgate.Marker, g zapgate.Gate, s *zapgate.Stage) error {
		base, resumable = b.Base(), s == nil
		if err := walkSlot(c, "", func(string, bool) error { return nil }); err != nil {
			return err
		}
		if op == "discard" && s == nil {
			result.State = "no-stage"
			return nil
		}
		if op != "discard" {
			physical, err := outside(b, c, file)
			if err != nil {
				return err
			}
			file = physical
		}
		if op == "export" && s != nil {
			return unsettled("offline stage")
		}
		manifest, err := familyManifest(b, m, op != "export")
		if err != nil {
			return err
		}
		switch op {
		case "export":
			result.State = zapgate.ReasonManualPause
			result.Digest, err = exportRoot(b, c, m, manifest, file)
			return err
		case "import":
			result.State = zapgate.Complete
			result.Digest, err = importRoot(c, m, g, s, file)
			return err
		case "discard":
			result = rootResult{zapgate.ReasonManualPause, digest}
			return discardRoot(c, g, *s, digest)
		}
		return errors.New("unknown operation")
	})
	// A closed gate refuses the amq commands that such a step names. An offline
	// stage also refuses resume, so the text names resume only without a stage.
	if blocked := (*unsettledStep)(nil); resumable && errors.As(err, &blocked) {
		err = &unsettledStep{blocked.rel, "the queue is paused, so first run amq-zap resume --root " + hookfile.ShellQuote(base) + "; then: " + blocked.step}
	}
	return result, err
}

// A temporary output stays private until all bytes and the second scan agree.
func exportRoot(b, c *fsq.DeliveryRoot, m zapgate.Marker, manifest *zapstate.Manifest, file string) (string, error) {
	parent := filepath.Dir(file)
	id, err := fsq.SnapshotDeliveryRoot(parent)
	if err != nil {
		return "", err
	}
	dir, err := fsq.OpenDeliveryRoot(parent, id)
	if err != nil {
		return "", err
	}
	defer func() { _ = dir.Close() }()
	if err := zapgate.CheckOutside(parent, b.FileInfo(), c.FileInfo()); err != nil {
		return "", err
	}
	if err := dir.VerifyBase(); err != nil {
		return "", err
	}
	leaf := filepath.Base(file)
	if _, err := dir.Lstat(leaf); !os.IsNotExist(err) {
		return "", fmt.Errorf("UNSUPPORTED_STATE: choose a new export file")
	}
	token, err := zapRandomID()
	if err != nil {
		return "", err
	}
	tmp := ".zap-export-" + token
	var hash string
	err = dir.CreateExclusiveStream(tmp, 0600, func(w io.Writer) error {
		var err error
		hash, err = writeCheckpoint(w, b, manifest)
		return err
	})
	if err != nil {
		return "", err
	}
	defer func() {
		if tmp != "" {
			_ = dir.Remove(tmp)
		}
	}()
	check, err := familyManifest(b, m, false)
	if err != nil {
		return "", err
	}
	if !reflect.DeepEqual(manifest, check) {
		return "", unsettled("family changed during export")
	}
	if err = dir.RenameNoReplace(tmp, leaf); err != nil {
		return "", err
	}
	tmp = ""
	return hash, dir.SyncDir(".")
}

func verifyStageFile(c *fsq.DeliveryRoot, name, hash string) (bool, error) {
	f, info, err := c.OpenRegularNoFollow(name)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	got, err := zapstate.Verify(f, archiveClassify)
	if err != nil || got != hash || !fsq.SingleLink(info) || info.Mode().Perm() != 0600 {
		return false, unsettled(name)
	}
	return true, nil
}

func importRoot(c *fsq.DeliveryRoot, m zapgate.Marker, g zapgate.Gate, s *zapgate.Stage, file string) (string, error) {
	if s != nil && s.State == zapgate.Discarding {
		return "", unsettled("discard in progress")
	}
	input, info, err := fsq.OpenRegularNoFollow(file)
	if err != nil {
		return "", err
	}
	defer func() { _ = input.Close() }()
	if !fsq.SingleLink(info) {
		return "", unsupported("input alias")
	}
	token, err := zapRandomID()
	if err != nil {
		return "", err
	}
	tmp := ".zap-import-" + token
	err = c.CreateExclusiveStream(tmp, 0600, func(w io.Writer) error {
		_, err := io.CopyN(w, input, info.Size())
		return err
	})
	if err != nil {
		return "", err
	}
	defer func() {
		if tmp != "" {
			_ = c.Remove(tmp)
		}
	}()
	f, _, err := c.OpenRegularNoFollow(tmp)
	if err != nil {
		return "", err
	}
	hash, err := zapstate.Verify(f, archiveClassify)
	_ = f.Close()
	if err != nil {
		return "", err
	}
	if s != nil && s.Digest != hash {
		return "", unsettled("different offline digest")
	}
	if s == nil {
		s = &zapgate.Stage{Env: m.Env, Incarnation: m.Incarnation, Digest: hash, State: zapgate.Importing, Scratch: tmp}
		if err = zapgate.SetStage(c, *s); err != nil {
			return "", err
		}
	}
	exists, err := verifyStageFile(c, zapgate.StageFile, hash)
	if err != nil {
		return "", err
	}
	if s.State == zapgate.Complete {
		if !exists {
			return "", unsettled(zapgate.StageFile)
		}
		return hash, nil
	}
	if err = zapgate.SetClosedReason(c, g, zapgate.ReasonStaged); err != nil {
		return "", err
	}
	if !exists {
		if s.Scratch != tmp {
			if err = removeScratch(c, *s); err != nil {
				return "", err
			}
			s.Scratch = tmp
			if err = zapgate.SetStage(c, *s); err != nil {
				return "", err
			}
		}
		if err = c.RenameNoReplace(tmp, zapgate.StageFile); err != nil {
			return "", err
		}
		tmp = ""
	}
	if err = c.SyncDir("."); err != nil {
		return "", err
	}
	s.State = zapgate.Complete
	s.Scratch = ""
	return hash, zapgate.SetStage(c, *s)
}

func removeScratch(c *fsq.DeliveryRoot, s zapgate.Stage) error {
	if s.Scratch == "" {
		return nil
	}
	exists, err := verifyStageFile(c, s.Scratch, s.Digest)
	if err != nil || !exists {
		return err
	}
	return c.Remove(s.Scratch)
}

func discardRoot(c *fsq.DeliveryRoot, g zapgate.Gate, s zapgate.Stage, hash string) error {
	if s.Digest != hash {
		return fmt.Errorf("UNSETTLED_STATE: check the digest with amq-zap status before discard")
	}
	exists, err := verifyStageFile(c, zapgate.StageFile, hash)
	if err != nil {
		return err
	}
	if !exists && s.State == zapgate.Complete {
		return unsettled(zapgate.StageFile)
	}
	s.State = zapgate.Discarding
	if err = zapgate.SetStage(c, s); err != nil {
		return err
	}
	if err = removeScratch(c, s); err != nil {
		return err
	}
	if exists {
		if err = c.Remove(zapgate.StageFile); err != nil {
			return err
		}
	}
	if err = c.SyncDir("."); err != nil {
		return err
	}
	if err = zapgate.SetClosedReason(c, g, zapgate.ReasonManualPause); err != nil {
		return err
	}
	return zapgate.ClearStage(c)
}
