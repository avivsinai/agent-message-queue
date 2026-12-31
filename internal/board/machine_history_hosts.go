package board

import (
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// MachineHistoryHost is one host's contribution to multi-host machine usage.
// It is omitted from JSON when no remote hosts are configured.
type MachineHistoryHost struct {
	Host       string        `json:"host"`
	Local      bool          `json:"local,omitempty"`
	Status     string        `json:"status"` // "ok", "stale", "unreachable"
	SourceTime *time.Time    `json:"source_time,omitempty"`
	AgeSeconds *int64        `json:"age_seconds,omitempty"`
	Error      string        `json:"error,omitempty"`
	Partial    bool          `json:"partial,omitempty"`
	Tokens     MachineTokens `json:"tokens"`
	CostUSD    *float64      `json:"cost_usd"`
	CostKind   string        `json:"cost_kind"`
	Unpriced   int64         `json:"unpriced_tokens"`
}

type pageMachineHost struct {
	Name, Status, Age, Tokens, Cost, Error string
	Alert                                  bool
}

type hostDedupKey struct {
	hour       time.Time
	harness    string
	model      string
	sessionKey string
	subagent   bool
}

type hostWinner struct {
	bucket  usage.HistoryBucket
	project string
	hostIdx int // 0 = local, 1..N = sortedRemote index + 1
}

func hostBucketTokens(c usage.Counts) int64 {
	return c.In + c.Out + c.CacheRead + c.CacheWrite
}

func machineHistoryWindowBounds(now time.Time, window string) (start *time.Time, currentHour time.Time) {
	now = now.UTC()
	currentHour = now.Truncate(time.Hour)
	if window == "all" {
		return nil, currentHour
	}
	dur := 7 * 24 * time.Hour
	switch window {
	case "5h":
		dur = 5 * time.Hour
	case "30d":
		dur = 30 * 24 * time.Hour
	}
	t := now.Add(-dur).Truncate(time.Hour)
	return &t, currentHour
}

func replaceBucketInAggregate(agg *machineAggregate, prev, next usage.HistoryBucket) {
	if agg == nil {
		return
	}
	agg.tokens.Input += next.Counts.In - prev.Counts.In
	agg.tokens.Output += next.Counts.Out - prev.Counts.Out
	agg.tokens.CacheRead += next.Counts.CacheRead - prev.Counts.CacheRead
	agg.tokens.CacheWrite += next.Counts.CacheWrite - prev.Counts.CacheWrite
	agg.tokens.Fresh += (next.Counts.In + next.Counts.Out) - (prev.Counts.In + prev.Counts.Out)
	agg.tokens.Total += hostBucketTokens(next.Counts) - hostBucketTokens(prev.Counts)
	agg.unpriced += next.Counts.Unpriced - prev.Counts.Unpriced
	if prev.Counts.Cost != nil || next.Counts.Cost != nil {
		var delta float64
		if next.Counts.Cost != nil {
			delta += *next.Counts.Cost
		}
		if prev.Counts.Cost != nil {
			delta -= *prev.Counts.Cost
		}
		if agg.cost != nil {
			v := *agg.cost + delta
			agg.cost = &v
		} else if next.Counts.Cost != nil {
			agg.addCost(*next.Counts.Cost, next.CostKind)
		}
	}
}

// applyRemoteUsageHosts merges deduplicated remote host usage snapshots into
// view for the requested window, populating view.Hosts and view.HostWarnings.
// When a session appears on more than one host in the same hour, the entry
// with the larger token count wins. When remote is empty, view is untouched.
func applyRemoteUsageHosts(view *MachineHistory, local *usage.HistoryViewSnapshot, remote []usage.RemoteHostRecord, now time.Time, window string) {
	if view == nil || len(remote) == 0 {
		return
	}
	if now.IsZero() && view.SourceTime != nil {
		now = *view.SourceTime
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = now.UTC()
	start, currentHour := machineHistoryWindowBounds(now, window)

	// Index local buckets by dedup key; when a session is copied between hosts,
	// the entry with the larger token count for the same hour wins.
	winners := map[hostDedupKey]hostWinner{}
	if local != nil {
		for _, b := range local.Merge.Buckets {
			hour := b.Time.UTC().Truncate(time.Hour)
			if start != nil && (hour.Before(*start) || hour.After(currentHour)) {
				continue
			}
			key := hostDedupKey{
				hour:       hour,
				harness:    b.Harness,
				model:      b.Model,
				sessionKey: usage.HostSessionKey(b.Harness, b.Session),
				subagent:   b.Subagent,
			}
			if prev, ok := winners[key]; !ok || hostBucketTokens(b.Counts) > hostBucketTokens(prev.bucket.Counts) {
				winners[key] = hostWinner{bucket: b, project: usage.SafeHostProjectLabel(b.Cwd), hostIdx: 0}
			}
		}
	}

	// Capture local totals before folding in remote buckets.
	var totalAgg machineAggregate
	localRow := MachineHistoryHost{
		Host:       "local",
		Local:      true,
		Status:     "ok",
		SourceTime: view.SourceTime,
		Partial:    view.Partial,
		CostKind:   "unpriced",
	}
	if view.TokenTotal != nil {
		localRow.Tokens = *view.TokenTotal
		totalAgg.tokens = *view.TokenTotal
	}
	if view.UnpricedTokens != nil {
		localRow.Unpriced = *view.UnpricedTokens
		totalAgg.unpriced = *view.UnpricedTokens
	}
	if view.CostUSD != nil {
		v := *view.CostUSD
		localRow.CostUSD = &v
		localRow.CostKind = view.CostKind
		totalAgg.addCost(v, view.CostKind)
	}

	// Index existing models and projects for deterministic merge.
	type modelEntry struct {
		model, harness string
		agg            machineAggregate
	}
	models := map[[2]string]*modelEntry{}
	for _, m := range view.Models {
		e := &modelEntry{model: m.Model, harness: m.Harness}
		e.agg.tokens = m.Tokens
		e.agg.unpriced = m.Unpriced
		if m.CostUSD != nil {
			e.agg.addCost(*m.CostUSD, m.CostKind)
		}
		models[[2]string{m.Model, m.Harness}] = e
	}
	type projEntry struct {
		id, label string
		agg       machineAggregate
	}
	projects := map[string]*projEntry{}
	for _, p := range view.Projects {
		e := &projEntry{id: p.ID, label: p.Label}
		e.agg.tokens = p.Tokens
		e.agg.unpriced = p.Unpriced
		if p.CostUSD != nil {
			e.agg.addCost(*p.CostUSD, p.CostKind)
		}
		projects[p.Label] = e
	}

	sortedRemote := slices.Clone(remote)
	sort.Slice(sortedRemote, func(i, j int) bool { return sortedRemote[i].Name < sortedRemote[j].Name })

	hosts := make([]MachineHistoryHost, 0, 1+len(sortedRemote))
	hosts = append(hosts, localRow)
	var warnings []string
	addedRemoteData := false

	for rIdx, rec := range sortedRemote {
		row := MachineHistoryHost{
			Host:     rec.Name,
			Status:   rec.Status,
			Error:    rec.Error,
			CostKind: "unpriced",
		}
		if row.Status == "" {
			row.Status = "unreachable"
		}
		if rec.Snapshot != nil {
			snap := rec.Snapshot
			st := snap.SourceTime.UTC()
			row.SourceTime = &st
			age := max(int64(now.Sub(st).Seconds()), 0)
			row.AgeSeconds = &age
			maxAge := rec.MaxAge
			if maxAge <= 0 {
				maxAge = usage.DefaultRemoteHostMaxAge
			}
			if row.Status == "ok" && now.Sub(st) > maxAge {
				row.Status = "stale"
				if row.Error == "" {
					row.Error = fmt.Sprintf("last reading %s ago", machineAge(age))
				}
			}
			row.Partial = snap.Partial || row.Status != "ok"

			var hostAgg machineAggregate
			for _, b := range snap.Buckets {
				hour := b.Time.UTC().Truncate(time.Hour)
				if start != nil && (hour.Before(*start) || hour.After(currentHour)) {
					continue
				}
				hb := usage.HistoryBucket{
					Time:     hour,
					Harness:  b.Harness,
					Model:    b.Model,
					Subagent: b.Subagent,
					Counts:   b.Counts,
					CostKind: b.CostKind,
				}
				label := b.Project
				if label == "" {
					label = "unknown"
				}
				key := hostDedupKey{
					hour:       hour,
					harness:    b.Harness,
					model:      b.Model,
					sessionKey: b.SessionKey,
					subagent:   b.Subagent,
				}
				prev, existed := winners[key]
				if existed && hostBucketTokens(hb.Counts) <= hostBucketTokens(prev.bucket.Counts) {
					continue
				}
				winners[key] = hostWinner{bucket: hb, project: label, hostIdx: rIdx + 1}
				addedRemoteData = true
				hostAgg.add(hb)

				mk := [2]string{b.Model, b.Harness}
				me := models[mk]
				if me == nil {
					me = &modelEntry{model: b.Model, harness: b.Harness}
					models[mk] = me
				}
				pe := projects[label]
				if pe == nil {
					pe = &projEntry{id: "remote:" + label, label: label}
					projects[label] = pe
				}

				if existed {
					replaceBucketInAggregate(&totalAgg, prev.bucket, hb)
					replaceBucketInAggregate(&me.agg, prev.bucket, hb)
					if prevProj := projects[prev.project]; prevProj != nil && prevProj == pe {
						replaceBucketInAggregate(&pe.agg, prev.bucket, hb)
					} else {
						if prevProj != nil {
							replaceBucketInAggregate(&prevProj.agg, prev.bucket, usage.HistoryBucket{})
						}
						pe.agg.add(hb)
					}
				} else {
					totalAgg.add(hb)
					me.agg.add(hb)
					pe.agg.add(hb)
				}
			}
			row.Tokens = hostAgg.tokens
			row.CostUSD = hostAgg.cost
			row.CostKind = machineCostKind(hostAgg)
			row.Unpriced = hostAgg.unpriced
		} else {
			row.Partial = true
		}

		if row.Status != "ok" {
			view.Partial = true
			ageNote := "no reading"
			if row.AgeSeconds != nil {
				ageNote = fmt.Sprintf("last reading %s ago", machineAge(*row.AgeSeconds))
			}
			if row.Error != "" && row.Error != ageNote {
				warnings = append(warnings, fmt.Sprintf("partial: host %s %s (%s; %s)", row.Host, row.Status, ageNote, row.Error))
			} else {
				warnings = append(warnings, fmt.Sprintf("partial: host %s %s (%s)", row.Host, row.Status, ageNote))
			}
		} else if row.Partial {
			view.Partial = true
			warnings = append(warnings, fmt.Sprintf("partial: host %s history incomplete", row.Host))
		}
		hosts = append(hosts, row)
	}

	if addedRemoteData {
		toks := totalAgg.tokens
		unpriced := totalAgg.unpriced
		view.TokenTotal = &toks
		view.CostUSD = totalAgg.cost
		view.CostKind = machineCostKind(totalAgg)
		view.UnpricedTokens = &unpriced
		if view.State == "empty" || view.State == "" {
			view.State = "ready"
		}
		// Rebuild sorted Models slice.
		modelRows := make([]MachineHistoryModel, 0, len(models))
		for _, me := range models {
			modelRows = append(modelRows, MachineHistoryModel{
				Model:    me.model,
				Harness:  me.harness,
				Tokens:   me.agg.tokens,
				CostUSD:  me.agg.cost,
				CostKind: machineCostKind(me.agg),
				Unpriced: me.agg.unpriced,
			})
		}
		sort.Slice(modelRows, func(i, j int) bool {
			ci, cj := costOrNeg(modelRows[i].CostUSD), costOrNeg(modelRows[j].CostUSD)
			if ci != cj {
				return ci > cj
			}
			if modelRows[i].Tokens.Total != modelRows[j].Tokens.Total {
				return modelRows[i].Tokens.Total > modelRows[j].Tokens.Total
			}
			if modelRows[i].Model != modelRows[j].Model {
				return modelRows[i].Model < modelRows[j].Model
			}
			return modelRows[i].Harness < modelRows[j].Harness
		})
		view.Models = modelRows

		// Rebuild sorted Projects slice.
		projRows := make([]MachineHistoryProject, 0, len(projects))
		for _, pe := range projects {
			projRows = append(projRows, MachineHistoryProject{
				ID:       pe.id,
				Label:    pe.label,
				Tokens:   pe.agg.tokens,
				CostUSD:  pe.agg.cost,
				CostKind: machineCostKind(pe.agg),
				Unpriced: pe.agg.unpriced,
			})
		}
		sort.Slice(projRows, func(i, j int) bool {
			ci, cj := costOrNeg(projRows[i].CostUSD), costOrNeg(projRows[j].CostUSD)
			if ci != cj {
				return ci > cj
			}
			if projRows[i].Tokens.Total != projRows[j].Tokens.Total {
				return projRows[i].Tokens.Total > projRows[j].Tokens.Total
			}
			return projRows[i].Label < projRows[j].Label
		})
		view.Projects = projRows
	}
	if view.Partial && view.State == "ready" {
		view.State = "partial"
	}
	view.Hosts = hosts
	view.HostWarnings = warnings
}

func costOrNeg(c *float64) float64 {
	if c == nil {
		return -1
	}
	return *c
}

func machineHostPages(hosts []MachineHistoryHost) []pageMachineHost {
	if len(hosts) == 0 {
		return nil
	}
	out := make([]pageMachineHost, 0, len(hosts))
	for _, h := range hosts {
		row := pageMachineHost{
			Name:   h.Host,
			Status: h.Status,
			Error:  h.Error,
			Alert:  h.Status != "ok" || h.Partial,
		}
		if h.AgeSeconds != nil {
			row.Age = machineAge(*h.AgeSeconds) + " old"
		}
		if h.Status == "unreachable" && h.Tokens.Total == 0 {
			row.Tokens = "—"
			row.Cost = "—"
		} else {
			row.Tokens = machineTokens(h.Tokens.Total)
			row.Cost = machineMoneyWithUnpriced(h.CostUSD, h.Unpriced)
		}
		out = append(out, row)
	}
	return out
}
