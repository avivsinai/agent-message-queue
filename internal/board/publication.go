package board

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

type rawPublication struct {
	base, journal []byte
}

// Separate hashes bind the boundary between the base and journal. The zero
// journal hash represents an absent file, distinct from a present empty one.
type publicationContent struct {
	base, journal [sha256.Size]byte
}

type publicationIdentity struct {
	content    publicationContent
	generation uint64
	directory  string
}

type publicationHeader struct {
	Schema     string `json:"schema"`
	Generation uint64 `json:"generation"`
	BaseRoot   string `json:"base_root"`
	BaseRootID string `json:"base_root_id"`
	ProjectID  string `json:"project_id"`
	HostID     string `json:"host_id"`
}

func (p rawPublication) content() publicationContent {
	content := publicationContent{base: sha256.Sum256(p.base)}
	if p.journal != nil {
		content.journal = sha256.Sum256(p.journal)
	}
	return content
}

func (s Store) matchesPublication(held Snapshot, content publicationContent) bool {
	return held.Generation != 0 &&
		held.publication == (publicationIdentity{content: content, generation: held.Generation, directory: s.Dir}) &&
		held.BaseRoot == s.BaseRoot && fsq.SamePersistedTreeIdentity(held.BaseRootID, s.BaseRootID) &&
		held.HostID == s.HostID && (s.ProjectID == "" || held.ProjectID == s.ProjectID)
}

func (s Store) validatePublicationBase(head publicationHeader) error {
	if head.BaseRoot != s.BaseRoot || !fsq.SamePersistedTreeIdentity(head.BaseRootID, s.BaseRootID) || head.HostID != s.HostID {
		return errors.New("board identity or state invalid; recovery required")
	}
	if s.ProjectID != "" && head.ProjectID != s.ProjectID {
		return ErrProjectChanged
	}
	return nil
}

func (s Store) readRawPublication() (rawPublication, error) {
	base, err := fsq.ReadRegularNoFollowBounded(filepath.Join(s.Dir, "snapshot.json"), snapshotLimit)
	if err != nil {
		return rawPublication{}, err
	}
	journal, err := fsq.ReadRegularNoFollowBounded(filepath.Join(s.Dir, journalName), snapshotLimit)
	if err != nil && !os.IsNotExist(err) {
		return rawPublication{}, err
	}
	return rawPublication{base: base, journal: journal}, nil
}

// checkPending runs under the publication lock before either hashing or reading.
func (s Store) checkPending() error {
	if _, err := os.Lstat(filepath.Join(s.Dir, "write-pending")); !os.IsNotExist(err) {
		return errors.New("board publication interrupted; recovery required")
	}
	return nil
}

// pendingContent verifies the same exact bytes as rawPublication.content while
// keeping the read buffer independent of the publication size.
func (s Store) pendingContent() (publicationContent, error) {
	content, _, err := s.pendingAppend(nil)
	return content, err
}

// pendingAppend also computes the journal hash that a successful append will
// publish, without reading the journal a second time.
func (s Store) pendingAppend(record *io.SectionReader) (content publicationContent, appended [sha256.Size]byte, err error) {
	if err = s.checkPending(); err != nil {
		return
	}
	for _, name := range []string{"snapshot.json", journalName} {
		path := filepath.Join(s.Dir, name)
		f, _, openErr := fsq.OpenRegularNoFollowBounded(path, snapshotLimit)
		h := sha256.New()
		missing := name == journalName && os.IsNotExist(openErr)
		if !missing {
			if openErr != nil {
				return content, appended, fmt.Errorf("board snapshot recovery required: %w", openErr)
			}
			n, readErr := io.Copy(h, io.LimitReader(f, snapshotLimit+1))
			_ = f.Close()
			if readErr != nil {
				return content, appended, fmt.Errorf("board snapshot recovery required: %w", readErr)
			}
			if n > snapshotLimit {
				return content, appended, fmt.Errorf("board snapshot recovery required: %s exceeds size bound", path)
			}
		}
		if name == "snapshot.json" {
			h.Sum(content.base[:0])
			continue
		}
		if !missing {
			h.Sum(content.journal[:0])
		}
		if record != nil {
			if _, err = io.CopyN(h, io.NewSectionReader(record, 0, record.Size()), record.Size()); err != nil {
				return
			}
		}
		h.Sum(appended[:0])
	}
	return content, appended, nil
}

// readPendingPublication captures the raw pair under the caller's publish lock
// and refuses any interrupted swap before using retained state.
func (s Store) readPendingPublication() (rawPublication, error) {
	if err := s.checkPending(); err != nil {
		return rawPublication{}, err
	}
	raw, err := s.readRawPublication()
	if err != nil {
		return rawPublication{}, fmt.Errorf("board snapshot recovery required: %w", err)
	}
	return raw, nil
}
