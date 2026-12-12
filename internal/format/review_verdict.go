package format

import (
	"errors"
	"fmt"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	// HandoffKey is the header context key written by amq handoff on a review_request.
	HandoffKey = "handoff"
	// ReviewVerdictKey is the header context key written by amq reply --verdict on a review_response.
	ReviewVerdictKey = "review_verdict"

	ReviewVerdictGo               = "go"
	ReviewVerdictChangesRequested = "changes_requested"
	ReviewVerdictHold             = "hold"
	ReviewVerdictTransferred      = "transferred"
)

// ReviewVerdict is a structured reviewer seat report bound to one exact commit.
type ReviewVerdict struct {
	Verdict    string `json:"verdict"`
	Commit     string `json:"commit"`
	TransferTo string `json:"transfer_to,omitempty"`
}

// IsValidCommitOID reports whether s is a full lowercase hex SHA-1 (40) or SHA-256 (64) OID.
func IsValidCommitOID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// IsValidReviewVerdict reports whether v is one of the ratified verdict values.
func IsValidReviewVerdict(v string) bool {
	switch v {
	case ReviewVerdictGo, ReviewVerdictChangesRequested, ReviewVerdictHold, ReviewVerdictTransferred:
		return true
	default:
		return false
	}
}

// HasContextKeyFold reports whether ctx contains any key matching target case-insensitively.
func HasContextKeyFold(ctx map[string]any, target string) bool {
	for k := range ctx {
		if strings.EqualFold(k, target) {
			return true
		}
	}
	return false
}

// ParseHandoffCommit extracts and validates context.handoff.commit.
func ParseHandoffCommit(ctx map[string]any) (string, bool, error) {
	if ctx == nil {
		return "", false, nil
	}
	raw, present := ctx[HandoffKey]
	if !present {
		return "", false, nil
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return "", true, errors.New("context.handoff must be an object")
	}
	commitVal, hasCommit := obj["commit"]
	if !hasCommit {
		return "", false, nil
	}
	commit, ok := commitVal.(string)
	if !ok || !IsValidCommitOID(commit) {
		return "", true, errors.New("context.handoff.commit must be a full lowercase hex commit id")
	}
	return commit, true, nil
}

// ParseReviewVerdict decodes and validates context.review_verdict from a
// normally decoded message context map. Unknown keys, case variants, null
// values, or invalid verdict/commit values return an error.
func ParseReviewVerdict(ctx map[string]any) (ReviewVerdict, bool, error) {
	if ctx == nil {
		return ReviewVerdict{}, false, nil
	}
	raw, present := ctx[ReviewVerdictKey]
	if !present {
		return ReviewVerdict{}, false, nil
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return ReviewVerdict{}, true, errors.New("context.review_verdict must be an object")
	}
	for k := range obj {
		if k != "verdict" && k != "commit" && k != "transfer_to" {
			return ReviewVerdict{}, true, fmt.Errorf("context.review_verdict contains unknown key %q", k)
		}
	}
	verdictVal, ok := obj["verdict"].(string)
	if !ok || !IsValidReviewVerdict(verdictVal) {
		return ReviewVerdict{}, true, errors.New("context.review_verdict.verdict must be go, changes_requested, hold, or transferred")
	}
	commitVal, ok := obj["commit"].(string)
	if !ok || !IsValidCommitOID(commitVal) {
		return ReviewVerdict{}, true, errors.New("context.review_verdict.commit must be a full lowercase hex commit id")
	}
	verdict := ReviewVerdict{Verdict: verdictVal, Commit: commitVal}
	transferTo, hasTransferTo := obj["transfer_to"]
	if verdictVal == ReviewVerdictTransferred {
		var valid bool
		verdict.TransferTo, valid = transferTo.(string)
		if !hasTransferTo || !valid || fsq.ValidateHandle(verdict.TransferTo) != nil || verdict.TransferTo == "user" {
			return ReviewVerdict{}, true, errors.New("context.review_verdict.transfer_to must be a valid agent handle for transferred")
		}
	} else if hasTransferTo {
		return ReviewVerdict{}, true, errors.New("context.review_verdict.transfer_to requires verdict transferred")
	}
	return verdict, true, nil
}
