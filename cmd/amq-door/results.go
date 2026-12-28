package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/lock"
)

const (
	resultLife = 30 * 24 * time.Hour
	// maxProgress bounds the result file of one message.
	maxProgress = 100
)

// result is what one successful call returned. It holds no message text.
type result struct {
	Digest string    `json:"digest"`
	Result delivery  `json:"result"`
	At     time.Time `json:"at"`
	// Claimed says that the message left the waiting mail.
	Claimed bool `json:"claimed,omitempty"`
}

// results are the calls that acted on one incoming message: at most one final
// reply or done, and the progress replies before it.
type results struct {
	Final    *result           `json:"final,omitempty"`
	Progress map[string]result `json:"progress,omitempty"`
}

func callDigest(tool, me, id, text string, progress bool) string {
	call, _ := json.Marshal([]any{tool, me, id, text, progress})
	return hashSecret(string(call))
}

func (s *state) resultFile(me, id string) (dir, name string) {
	return filepath.Join(s.dir, "results", me), hashSecret(id) + ".json"
}

func (s *state) readResults(me, id string, now time.Time) (results, error) {
	dir, name := s.resultFile(me, id)
	data, err := readOwned(filepath.Join(dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return results{}, nil
	}
	if err != nil {
		return results{}, err
	}
	var r results
	if err := decodeStrict(data, &r); err != nil {
		return results{}, fmt.Errorf("the stored results of %s: %w", me, err)
	}
	if r.Final != nil && now.Sub(r.Final.At) >= resultLife {
		r.Final = nil
	}
	for digest, p := range r.Progress {
		if now.Sub(p.At) >= resultLife {
			delete(r.Progress, digest)
		}
	}
	return r, nil
}

func (s *state) writeResults(me, id string, r results) error {
	dir, name := s.resultFile(me, id)
	if err := privateDir(dir); err != nil {
		return err
	}
	return writePrivate(dir, name, r)
}

// answer performs one final reply, one done, or one progress reply. A repeated
// call gets the stored result, and a different final call is refused.
func (d *door) answer(ctx context.Context, l login, tool, id, text string, progress bool) (delivery, error) {
	var public delivery
	err := d.change(ctx, l, func() error {
		now := time.Now()
		digest := callDigest(tool, l.name, id, text, progress)
		stored, err := d.state.readResults(l.name, id, now)
		if err != nil {
			return err
		}
		if p, ok := stored.Progress[digest]; ok {
			public = p.Result
			return nil
		}
		if stored.Final != nil {
			if stored.Final.Digest != digest {
				return refusal("This message already has a different final result.")
			}
			public = stored.Final.Result
			return d.finishClaim(ctx, l.name, id, stored)
		}
		it, err := d.amq.find(ctx, l.name, id)
		if err != nil {
			return err
		}
		if progress && len(stored.Progress) >= maxProgress {
			return refusal("This message has too many progress replies. Send the final reply.")
		}
		if tool == "done" {
			if err := d.amq.requireNoOpenRequest(ctx, l.name, id); err != nil {
				return err
			}
		}
		// Writing the record unchanged proves that the result can be stored.
		if err := d.state.writeResults(l.name, id, stored); err != nil {
			return fmt.Errorf("%w (%w)", refusal("The door cannot store the result of this call, so it did nothing. The operator must look at the door."), err)
		}
		if tool == "done" {
			if err := d.amq.claim(ctx, l.name, id); err != nil {
				return err
			}
			public = delivery{Status: "done", MessageID: id}
		} else if public, err = d.amq.reply(ctx, l.name, it, text, progress); err != nil {
			return err
		}
		r := result{Digest: digest, Result: public, At: now, Claimed: tool == "done"}
		if progress {
			if stored.Progress == nil {
				stored.Progress = map[string]result{}
			}
			stored.Progress[digest] = r
		} else {
			stored.Final = &r
		}
		if err := d.state.writeResults(l.name, id, stored); err != nil {
			effect := "The message is closed"
			if tool != "done" {
				effect = "The message was sent"
			}
			if !progress && !r.Claimed {
				// A closed message cannot get a second final reply.
				err = errors.Join(err, d.amq.claim(ctx, l.name, id))
			}
			return fmt.Errorf("%w (%w)", refusal(effect+", but the door could not store the result, so it cannot recognise a repeat of this call. Do not repeat it."), err)
		}
		if progress {
			return nil
		}
		return d.finishClaim(ctx, l.name, id, stored)
	})
	return public, err
}

// finishClaim takes an answered message out of the waiting mail, once.
func (d *door) finishClaim(ctx context.Context, me, id string, stored results) error {
	if stored.Final.Claimed {
		return nil
	}
	if err := d.amq.claim(ctx, me, id); err != nil {
		return fmt.Errorf("%w (%w)", refusal("The reply was sent, but the message still waits. Repeat the same call to close it; the reply is not sent again."), err)
	}
	stored.Final.Claimed = true
	if err := d.state.writeResults(me, id, stored); err != nil {
		d.log.Printf("save the claim for %s: %v", me, err)
	}
	return nil
}

// sweepResults deletes the result files that no call changed for resultLife.
func (s *state) sweepResults(now time.Time) error {
	names, err := s.seatNames()
	if err != nil {
		return err
	}
	for _, name := range names {
		release, ok, err := lock.TryExclusive(s.lockPath(name, lockCalls))
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		err = sweepDir(filepath.Join(s.dir, "results", name), now)
		release()
		if err != nil {
			return err
		}
	}
	return nil
}

func sweepDir(dir string, now time.Time) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if now.Sub(info.ModTime()) >= resultLife {
			if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}
