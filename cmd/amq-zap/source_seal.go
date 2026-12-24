package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapworktree"
)

// Keep the sealed files pinned until Offer has consumed them.
type sourceSeal struct {
	offer zaptx.Offer
	files []*os.File
}

func (s *sourceSeal) close() {
	for _, f := range s.files {
		_ = f.Close()
	}
}

func (s *sourceSeal) reader() io.Reader {
	readers := make([]io.Reader, len(s.files))
	for i, f := range s.files {
		readers[i] = io.NewSectionReader(f, 0, s.offer.Artifacts[i].Size)
	}
	return io.MultiReader(readers...)
}

func (s *sourceSeal) add(dir *fsq.DeliveryRoot, artifact zaptx.Artifact) error {
	name := artifact.Name
	f, info, err := dir.OpenRegularNoFollow(name)
	if err != nil {
		return err
	}
	s.files = append(s.files, f)
	if !fsq.SingleLink(info) || info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("UNSAFE_PATH: inspect sealed artifact %q", name)
	}
	hash := sha256.New()
	n, err := io.Copy(hash, f)
	if err != nil {
		return err
	}
	if n != info.Size() {
		return unsettled("artifact size changed")
	}
	if err := f.Sync(); err != nil {
		return err
	}
	artifact.Size, artifact.SHA256 = n, hex.EncodeToString(hash.Sum(nil))
	s.offer.Artifacts = append(s.offer.Artifacts, artifact)
	return nil
}

func (s *sourceSeal) build(ctx context.Context, slot zapslot.Slot, p planReport, tx string, waivers map[zapstate.Handoff]bool) error {
	s.offer.Tx = tx
	return zapgate.WithTransferFamily(slot.Root, func(b, c *fsq.DeliveryRoot, m zapgate.Marker, g zapgate.Gate) error {
		if m.Incarnation != slot.Incarnation || m.Control != slot.Control || g.Generation != p.Source.Generation+1 {
			return zaptx.ErrConflict
		}
		scope, err := loadPlanScope(ctx, slot.Workspace, slot.Env, slot.Root)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(scope, p.Scope) {
			return unsettled("scope changed during transfer")
		}
		if err := p.inspectQueue(m); err != nil {
			return err
		}
		if err := scope.checkTracker(ctx, slot.Workspace); err != nil {
			return err
		}
		dir, err := zaptx.StartSealLocked(c, g, tx)
		if err != nil {
			return err
		}
		defer func() { _ = dir.Close() }()
		manifest, err := familyManifest(b, m, false)
		if err != nil {
			return err
		}
		// The plan is advisory. A seat may have sent a newer note before admission closed.
		sealed := *manifest
		sealed.Handoffs, err = planHandoffs(slot.Root, slot.Workspace, manifest.Roots, waivers)
		if err != nil {
			return err
		}
		if err := dir.CreateExclusiveStream("root", 0600, func(w io.Writer) error {
			_, err := writeCheckpoint(w, b, &sealed)
			return err
		}); err != nil {
			return err
		}
		if err := s.add(dir, zaptx.Artifact{Name: "root"}); err != nil {
			return err
		}
		for i, repo := range scope.Repositories {
			name := fmt.Sprintf("repo-%d", i)
			paths, err := repo.paths(ctx, slot.Workspace, slot.Control)
			if err != nil {
				return err
			}
			if err := dir.VerifyBase(); err != nil {
				return err
			}
			exported, err := zapworktree.ZapWorktreeExport(ctx, paths[0], paths, filepath.Join(dir.Base(), name))
			if err != nil {
				return err
			}
			artifact, err := repo.bindExport(slot.Workspace, name, exported)
			if err != nil {
				return err
			}
			if err := s.add(dir, artifact); err != nil {
				return err
			}
		}
		check, err := familyManifest(b, m, false)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(manifest, check) {
			return unsettled("family changed during sealing")
		}
		if err := zaptx.ValidateArtifacts(s.offer.Artifacts); err != nil {
			return err
		}
		data, err := json.Marshal(s.offer.Artifacts)
		if err != nil {
			return err
		}
		digest := sha256.Sum256(data)
		s.offer.ManifestDigest = hex.EncodeToString(digest[:])
		if err := dir.CreateExclusiveFile("manifest.json", data, 0600); err != nil {
			return err
		}
		if err := dir.SyncDir("."); err != nil {
			return err
		}
		if err := c.SyncDir("."); err != nil {
			return err
		}
		return zaptx.CommitSealLocked(c, g, tx, s.offer.ManifestDigest)
	})
}
