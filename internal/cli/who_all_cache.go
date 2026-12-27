package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

const (
	whoCacheDir    = "who"
	whoCacheSchema = 1
	// A record holds one signed list in base64 and three times.
	maxWhoCacheBytes = 2 * xferv3.MaxWhoReplyBytes
)

// whoRecord is the last valid list of one binding and the local times of the
// contact with its issuer. It is display data: nothing routes, authorizes or
// writes a queue from it.
type whoRecord struct {
	Schema      int       `json:"schema"`
	Signed      []byte    `json:"signed,omitempty"`
	Asked       time.Time `json:"asked,omitzero"`        // start of the exchange that gave Signed
	Contact     time.Time `json:"contact,omitzero"`      // last valid answer
	SilentSince time.Time `json:"silent_since,omitzero"` // first miss after Contact
	Missed      time.Time `json:"missed,omitzero"`       // last miss after Contact

	card xferv3.WhoCard
}

// whoAttempt is the outcome of one exchange. A nil answer is a miss.
type whoAttempt struct {
	asked, ended time.Time
	answer       *xferv3.WhoAnswer
}

func (r whoRecord) hasCard() bool { return len(r.Signed) > 0 }

// after adds one attempt. Two runs can end in another order than they began,
// so the local times decide, and the clock of the issuer decides between two
// exchanges that overlap. A stored time after now comes from a local clock
// that was set back; it wins over nothing.
func (r whoRecord) after(attempt whoAttempt, now time.Time) whoRecord {
	contactValid := !r.Contact.IsZero() && !r.Contact.After(now)
	if attempt.answer == nil {
		if contactValid && attempt.asked.Before(r.Contact) {
			return r
		}
		if r.SilentSince.IsZero() || attempt.asked.Before(r.SilentSince) {
			r.SilentSince = attempt.asked
		}
		if r.Missed.Before(attempt.asked) || r.Missed.After(now) {
			r.Missed = attempt.asked
		}
		return r
	}
	card := attempt.answer.Card
	overlap := r.Asked.Before(attempt.ended) && attempt.asked.Before(r.Contact)
	if !r.hasCard() || r.Asked.After(now) || !attempt.asked.Before(r.Contact) || overlap && !card.Observed.Before(r.card.Observed) {
		r.Signed, r.Asked, r.card = attempt.answer.Signed(), attempt.asked, card
	}
	if !contactValid || r.Contact.Before(attempt.ended) {
		r.Contact = attempt.ended
	}
	if !r.SilentSince.After(attempt.ended) || r.SilentSince.After(now) {
		r.SilentSince = time.Time{}
	}
	// A later miss can be stored before this answer. It starts a new silence.
	if r.SilentSince.IsZero() && r.Missed.After(r.Contact) && !r.Missed.After(now) {
		r.SilentSince = r.Missed
	}
	if r.SilentSince.IsZero() {
		r.Missed = time.Time{}
	}
	return r
}

// cacheName binds a record to the complete pairing, the project and the
// scope, so a changed pin never finds the rows of the old one.
func (p whoPeer) cacheName() string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%x\n%q\n%q\n", p.Pairing, p.Binding.Project, p.Binding.Scope.Session()))
	return hex.EncodeToString(sum[:])
}

// keep adds the attempt to the stored record of the binding and returns the
// result. An error means that the result was not stored; it can still be
// shown. The caller holds the guard of the binding, which comes before the
// lock of the record.
func (p whoPeer) keep(ctx context.Context, attempt whoAttempt, now func() time.Time) (whoRecord, error) {
	home, err := openWhoHome()
	if err != nil {
		return whoRecord{}.after(attempt, now()), err
	}
	defer func() { _ = home.Close() }()
	name := p.cacheName()
	record := p.stored(home, name).after(attempt, now())
	file, err := home.OpenLockFile(whoCacheDir, name+".lock", 0o600)
	if err != nil {
		return record, err
	}
	defer func() { _ = file.Close() }()
	stopped := func() bool { return ctx.Err() != nil }
	err = lock.WithExclusiveFileLockUntilFile(file, stopped, func() error {
		record = p.stored(home, name).after(attempt, now())
		record.Schema = whoCacheSchema
		raw, err := json.Marshal(record)
		if err != nil {
			return err
		}
		_, err = home.WriteFileAtomic(whoCacheDir, name+".json", append(raw, '\n'), 0o600)
		return err
	})
	return record, err
}

// stored reads the record of the binding. A missing, damaged or foreign one
// is the zero record, which knows nothing until the next valid answer.
func (p whoPeer) stored(home *fsq.DeliveryRoot, name string) whoRecord {
	record, err := p.readStored(home, name)
	if err != nil {
		return whoRecord{}
	}
	return record
}

func (p whoPeer) readStored(home *fsq.DeliveryRoot, name string) (whoRecord, error) {
	file, _, err := home.OpenRegularNoFollow(filepath.Join(whoCacheDir, name+".json"))
	if err != nil {
		return whoRecord{}, err
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.LimitReader(file, maxWhoCacheBytes+1))
	if err != nil {
		return whoRecord{}, err
	}
	var record whoRecord
	if len(raw) > maxWhoCacheBytes {
		return whoRecord{}, errors.New("agent list record is too large")
	}
	if err := json.Unmarshal(raw, &record); err != nil {
		return whoRecord{}, err
	}
	if record.Schema != whoCacheSchema || record.hasCard() == record.Asked.IsZero() || record.hasCard() == record.Contact.IsZero() {
		return whoRecord{}, errors.New("agent list record is not valid")
	}
	if record.hasCard() {
		answer, err := xferv3.OpenWho(record.Signed, p.Key, p.Binding)
		if err != nil {
			return whoRecord{}, err
		}
		record.card = answer.Card
	}
	return record, nil
}

func openWhoHome() (*fsq.DeliveryRoot, error) {
	dir, err := amqhome.EnsureDir()
	if err != nil {
		return nil, err
	}
	identity, err := fsq.SnapshotDeliveryRoot(dir)
	if err != nil {
		return nil, err
	}
	return fsq.OpenDeliveryRoot(dir, identity)
}
