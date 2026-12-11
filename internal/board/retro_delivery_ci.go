package board

import "time"

type retroDeliveryCIKey struct{ repository, sha string }

type retroDeliveryCIResult struct {
	ci      *RetroDeliveryCI
	reasons []string
}

type retroDeliveryCIIndex struct {
	tracked     map[string]bool
	unavailable map[string]bool
	commits     map[retroDeliveryCIKey][]CommitChecks
}

func newRetroDeliveryCIIndex(results []NamedResult) retroDeliveryCIIndex {
	index := retroDeliveryCIIndex{
		tracked: map[string]bool{}, unavailable: map[string]bool{},
		commits: map[retroDeliveryCIKey][]CommitChecks{},
	}
	for _, result := range results {
		for _, repository := range result.Result.RepositoryRoots {
			canonical, ok := canonicalRetroRepository(repository)
			if !ok {
				continue
			}
			index.tracked[canonical] = true
			if result.Result.ReadFailed {
				index.unavailable[canonical] = true
			}
		}
		for _, commit := range result.Result.CommitChecks {
			canonical, ok := canonicalRetroRepository(commit.Repository)
			if !ok || validModelSHA(commit.SHA) != nil {
				continue
			}
			commit.Repository = canonical
			index.tracked[canonical] = true
			// Cached evidence can outlive the local root mapping. Preserve
			// its failed-read state even when no root was retained.
			if result.Result.ReadFailed {
				index.unavailable[canonical] = true
			}
			key := retroDeliveryCIKey{repository: canonical, sha: commit.SHA}
			index.commits[key] = append(index.commits[key], commit)
		}
	}
	return index
}

func (i retroDeliveryCIIndex) lookup(repository, sha string) (result retroDeliveryCIResult) {
	repository, ok := canonicalRetroRepository(repository)
	if !ok {
		return retroDeliveryCIResult{reasons: []string{"repo_not_tracked"}}
	}
	if !i.tracked[repository] {
		return retroDeliveryCIResult{reasons: []string{"repo_not_tracked"}}
	}
	commits := i.commits[retroDeliveryCIKey{repository: repository, sha: sha}]
	if len(commits) == 0 {
		if i.unavailable[repository] {
			return retroDeliveryCIResult{reasons: []string{"ci_unavailable"}}
		}
		return retroDeliveryCIResult{reasons: []string{"sha_not_observed"}}
	}
	if i.unavailable[repository] {
		defer func() { result.reasons = append(result.reasons, "ci_stale") }()
	}
	groups := map[retroDeliveryCheckGroup]map[retroDeliveryCheckInstance]CheckRun{}
	verdict, truncated, conflict := "", false, false
	for _, commit := range commits {
		if verdict == "" {
			verdict = commit.Verdict
		} else if verdict != commit.Verdict {
			conflict = true
		}
		truncated = truncated || commit.Truncated
		for _, run := range commit.Runs {
			if run.Context == "" && run.Name == "" {
				conflict = true
				continue
			}
			group := retroDeliveryCheckGroup{Name: run.Name, Workflow: run.Workflow, App: run.App}
			if run.Context != "" {
				group = retroDeliveryCheckGroup{Context: run.Context}
			}
			instances := groups[group]
			if instances == nil {
				instances = map[retroDeliveryCheckInstance]CheckRun{}
				groups[group] = instances
			}
			key := retroDeliveryCheckInstance{id: run.ID, startedAt: run.StartedAt, createdAt: run.CreatedAt}
			if previous, ok := instances[key]; ok && previous.Conclusion != run.Conclusion {
				conflict = true
				continue
			}
			instances[key] = run
		}
	}
	if truncated && len(groups) == 0 {
		return retroDeliveryCIResult{reasons: []string{"checks_truncated"}}
	}
	if len(groups) == 0 && verdict == "" {
		return retroDeliveryCIResult{reasons: []string{"no_checks"}}
	}
	if conflict {
		return retroDeliveryCIResult{reasons: []string{"ambiguous_checks"}}
	}
	if verdict == "EXPECTED" {
		verdict = "PENDING"
	}
	switch verdict {
	case "SUCCESS", "FAILURE", "ERROR", "PENDING":
	default:
		return retroDeliveryCIResult{reasons: []string{"ci_unavailable"}}
	}
	retries, known, ambiguous := retroDeliveryRetries(groups)
	if ambiguous {
		return retroDeliveryCIResult{reasons: []string{"ambiguous_checks"}}
	}
	result = retroDeliveryCIResult{ci: &RetroDeliveryCI{Verdict: verdict}, reasons: []string{}}
	if known && !truncated {
		result.ci.Retries = &retries
	} else if !known {
		result.reasons = append(result.reasons, "check_run_id_unavailable")
	}
	if truncated {
		result.reasons = append(result.reasons, "checks_truncated")
	}
	return result
}

type retroDeliveryCheckGroup struct {
	Name, Context, Workflow, App string
}

type retroDeliveryCheckInstance struct {
	id                   int64
	startedAt, createdAt time.Time
}

func retroDeliveryRetries(groups map[retroDeliveryCheckGroup]map[retroDeliveryCheckInstance]CheckRun) (int, bool, bool) {
	retries := 0
	known := true
	for _, instances := range groups {
		if len(instances) == 0 {
			return 0, false, true
		}
		for _, run := range instances {
			if run.ID <= 0 {
				known = false
			}
		}
		retries += len(instances) - 1
	}
	return retries, known, false
}
