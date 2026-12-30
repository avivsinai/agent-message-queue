package launch

import (
	"errors"
	"os"
	"slices"
	"strings"
)

const trustFactsVersion = 1

// TrustFacts names declaration areas without retaining their values. The full
// semantic digest remains the authority check; these digests only explain a
// mismatch to a coordinator. Per-seat maps let added seats affect only Seats.
type TrustFacts struct {
	Version        int               `json:"version"`
	SemanticDigest string            `json:"semantic_digest"`
	Seats          string            `json:"seats"`
	Harness        map[string]string `json:"harness"`
	Models         map[string]string `json:"models"`
	Flags          map[string]string `json:"flags"`
}

func declarationTrustFacts(request ReconcileRequest) TrustFacts {
	facts := TrustFacts{
		Version: trustFactsVersion, Harness: map[string]string{},
		Models: map[string]string{}, Flags: map[string]string{},
	}
	// These values contain only JSON-supported declaration fields.
	digest := func(value any) string { sum, _ := digestCanonical(value); return sum }
	seats := make([]string, 0, len(request.Config.Agents))
	flags := request.Config.executionDeclaration()
	flags.Agents = slices.Clone(flags.Agents)
	for i, agent := range request.Config.Agents {
		seats = append(seats, agent.Handle)
		program := ""
		args := []string{}
		if len(agent.Command) > 0 {
			program = agent.Command[0]
			args = agent.Command[1:]
		}
		model, static, ok := splitResumeModelArgs(agent.Adapter, args)
		if !ok {
			model, static = nil, args
		}
		facts.Harness[agent.Handle] = digest(struct{ Adapter, Program string }{agent.Adapter, program})
		facts.Models[agent.Handle] = digest(model)
		flags.Agents[i].Handle = ""
		flags.Agents[i].Adapter = ""
		flags.Agents[i].Command = static
		facts.Flags[agent.Handle] = digest(flags.Agents[i])
	}
	flags.Agents = nil
	flags.Consultants = nil
	// The empty key holds project flags and cannot collide with a valid handle.
	facts.Flags[""] = digest(flags)
	facts.Seats = digest(seats)
	return facts
}

func splitResumeModelArgs(provider string, args []string) (model, static []string, ok bool) {
	normalized := make([]string, 0, len(args))
	for _, arg := range args {
		switch {
		case strings.HasPrefix(arg, "--model="):
			normalized = append(normalized, "--model", strings.TrimPrefix(arg, "--model="))
		case provider == AgyProvider && strings.HasPrefix(arg, "--effort="):
			normalized = append(normalized, "--effort", strings.TrimPrefix(arg, "--effort="))
		default:
			normalized = append(normalized, arg)
		}
	}
	return splitModelArgs(provider, normalized)
}

// CheckResumeDeclaration compares a coordinator's declaration with facts saved
// by the owner. Missing or legacy facts keep the existing full-digest path.
func CheckResumeDeclaration(request ReconcileRequest) (bool, *ReconcileResult) {
	if request.TrustStore == nil {
		return false, nil
	}
	record, _, err := request.TrustStore.readWithLegacyFallback()
	if errors.Is(err, os.ErrNotExist) {
		result := resumeDeclarationRefusal(request.Session, nil)
		result.Detail = "no owner-approved plan for this session"
		return false, &result
	}
	if err != nil {
		return false, nil
	}
	approved, err := request.TrustStore.readFacts()
	if err != nil || approved == nil || approved.SemanticDigest != record.SemanticDigest {
		return false, nil
	}
	current := declarationTrustFacts(request)
	differences := make([]string, 0, 4)
	if approved.Seats != current.Seats {
		differences = append(differences, "seats")
	}
	for _, field := range []struct {
		name             string
		approved, actual map[string]string
	}{
		{"harness", approved.Harness, current.Harness},
		{"models", approved.Models, current.Models},
		{"flags", approved.Flags, current.Flags},
	} {
		for handle, digest := range field.actual {
			if before, ok := field.approved[handle]; ok && before != digest {
				differences = append(differences, field.name)
				break
			}
		}
	}
	if len(differences) == 0 {
		return true, nil
	}
	result := resumeDeclarationRefusal(request.Session, differences)
	return false, &result
}

func resumeDeclarationRefusal(session string, areas []string) ReconcileResult {
	return ReconcileResult{
		Session: session, Outcome: OutcomeActionRequired, AggregateCode: 6,
		Reason: "untrusted_config_digest", Remedy: launchTrustRemedy, TrustAreas: areas,
		Detail: "declaration differs from approved plan: " + strings.Join(areas, ", "),
	}
}
