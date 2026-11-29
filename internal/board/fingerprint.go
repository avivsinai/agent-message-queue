package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// AcquisitionFingerprint digests everything a commit would fold into the
// snapshot except the pass-stamped clocks: source emission order, item
// timestamps, roster and usage ages, and the usage windows move every pass
// while the content behind them does not. Message bodies are stripped (the
// evidence hash carries their content), so a fingerprint equal to the
// published one means the acquisition would change nothing a view reads.
// FirstSeen and HistoryBaseline are one-time stamps: observeMessages adds
// them only once, so identical-content inputs differ only in the clocks
// this digest zeroes.
func AcquisitionFingerprint(a Acquisition) string {
	results := make([]NamedResult, 0, len(a.Input.Results))
	for _, nr := range a.Input.Results {
		r := nr.Result
		r.ObservedAt = time.Time{}
		for i := range r.Items {
			it := r.Items[i]
			it.UpdatedAt = time.Time{}
			it.Reason.Since = time.Time{}
			for j := range it.Evidence {
				it.Evidence[j].At = time.Time{}
			}
			r.Items[i] = it
		}
		for i := range r.Roster {
			entry := r.Roster[i]
			entry.OldestUnreadAgeSeconds = 0
			entry.PresenceAgeSeconds = 0
			entry.PresenceSource = ""
			entry.LastSentAt = time.Time{}
			entry.LastReadAt = time.Time{}
			r.Roster[i] = entry
		}
		results = append(results, NamedResult{Name: nr.Name, Result: r})
	}
	// Sources emit items in read order; a sort by name (then content) keeps
	// the digest independent of it.
	sort.Slice(results, func(i, j int) bool { return results[i].Name < results[j].Name })
	var view UsageView
	if a.Usage != nil {
		view = zeroUsageClocks(*a.Usage)
	}
	messages := make([]Message, 0, len(a.Messages))
	for _, m := range a.Messages {
		m.Body = ""
		messages = append(messages, m)
	}
	type digestAcquisition struct {
		ProjectID      string
		NotifierHandle string
		Results        []NamedResult
		Known          map[string]string
		Config         Config
		Usage          *UsageView
		UsageState     string
		Messages       []Message
	}
	return digestValue(digestAcquisition{
		ProjectID:      a.ProjectID,
		NotifierHandle: a.NotifierHandle,
		Results:        results,
		Known:          a.Input.Known,
		Config:         a.Input.Config,
		Usage:          &view,
		UsageState:     a.UsageState,
		Messages:       messages,
	})
}

// zeroUsageClocks copies v with the read-time clocks zeroed: the trailing
// windows move every pass, the spend behind them does not.
func zeroUsageClocks(v UsageView) UsageView {
	zero := func(u Usage) Usage {
		u.WindowFrom = time.Time{}
		u.AsOf = time.Time{}
		u.LastAt = time.Time{}
		return u
	}
	out := v
	out.Fleet = make([]Usage, len(v.Fleet))
	for i, u := range v.Fleet {
		out.Fleet[i] = zero(u)
	}
	out.Accounts = make([]AccountUsage, len(v.Accounts))
	for i, acc := range v.Accounts {
		acc.Limits = make([]usage.Limit, len(acc.Limits))
		for j, l := range acc.Limits {
			l.AsOf = time.Time{}
			if l.ResetsAt != nil {
				t := time.Time{}
				l.ResetsAt = &t
			}
			acc.Limits[j] = l
		}
		acc.Workers = make([]WorkerUsage, len(acc.Workers))
		for j, w := range acc.Workers {
			w.Usage = make([]Usage, len(w.Usage))
			for k, u := range w.Usage {
				w.Usage[k] = zero(u)
			}
			acc.Workers[j] = w
		}
		acc.Models = make([]ModelUsage, len(acc.Models))
		for j, m := range acc.Models {
			m.Usage = make([]Usage, len(m.Usage))
			for k, u := range m.Usage {
				m.Usage[k] = zero(u)
			}
			acc.Models[j] = m
		}
		acc.Other = make([]Usage, len(acc.Other))
		for j, u := range acc.Other {
			acc.Other[j] = zero(u)
		}
		out.Accounts[i] = acc
	}
	out.FleetModels = make([]ModelUsage, len(v.FleetModels))
	for i, m := range v.FleetModels {
		m.Usage = make([]Usage, len(m.Usage))
		for k, u := range m.Usage {
			m.Usage[k] = zero(u)
		}
		out.FleetModels[i] = m
	}
	return out
}

// ErrAcquisitionUnchanged reports that this acquisition matches the
// published fingerprint; Commit ends without staging, reading or
// publishing. The watch prints one line and the pass is done.
var ErrAcquisitionUnchanged = errors.New("board acquisition unchanged")

// maxHeartbeat is how long a watch may skip publication while the
// acquisition stays unchanged. It is half the freshness bound, so a quiet
// board always republishes before CheckFreshness could read it stale: the
// skip can never make a healthy sync serve a STALE banner.
func maxHeartbeat(cfg Config) time.Duration {
	window := FreshnessWindow(cfg)
	if window <= 0 {
		window = DefaultConfig().LivenessWindow
	}
	return window / 2
}

// publishedHeartbeat is the cheap probe behind the no-op skip: the
// published acquisition fingerprint, its publication time and generation,
// read from the effective published bytes with no parse and no evidence
// walk. The fingerprint lives in the journal-replayed document, so the
// probe is one base read, one journal replay and a tiny unmarshal.
func (s Store) publishedHeartbeat(ctx context.Context) (string, time.Time, uint64, error) {
	if ctx.Err() != nil {
		return "", time.Time{}, 0, ctx.Err()
	}
	if err := s.safeDirectory(); err != nil {
		return "", time.Time{}, 0, err
	}
	doc, err := s.readPendingDocument()
	if err != nil {
		return "", time.Time{}, 0, err
	}
	var head struct {
		AcquisitionFingerprint string    `json:"acquisition_fingerprint,omitempty"`
		PublishedAt            time.Time `json:"published_at"`
		Generation             uint64    `json:"generation"`
	}
	if err := json.Unmarshal(doc.data, &head); err != nil {
		return "", time.Time{}, 0, fmt.Errorf("board snapshot recovery required: %w", err)
	}
	return head.AcquisitionFingerprint, head.PublishedAt, head.Generation, nil
}

// PublishedGeneration reports the effective published generation with one
// base read, one journal replay and a tiny unmarshal — no full parse and
// no evidence walk. Serve uses it to keep the last parsed snapshot while
// the published bytes stay put.
func (s Store) PublishedGeneration(ctx context.Context) (uint64, error) {
	_, _, generation, err := s.publishedHeartbeat(ctx)
	return generation, err
}

// unchangedAcquisition reports whether the acquisition's fingerprint
// matches the published one and the published generation is young enough
// to skip: true lets Commit end the pass without a commit.
func (s Store) unchangedAcquisition(ctx context.Context, fingerprint string, cfg Config, now time.Time) (bool, error) {
	published, publishedAt, _, err := s.publishedHeartbeat(ctx)
	if err != nil {
		return false, err
	}
	return published != "" && published == fingerprint && now.Sub(publishedAt) < maxHeartbeat(cfg), nil
}
