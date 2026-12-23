package boardcontract

import "testing"

func TestParseReviewVerdictAndHandoffCommit(t *testing.T) {
	sha1 := "80ef0901ad9a7ab0ac288422437bb300270e846f"
	sha256 := "80ef0901ad9a7ab0ac288422437bb300270e846f80ef0901ad9a7ab0ac288422"

	for _, verdict := range []string{ReviewVerdictGo, ReviewVerdictChangesRequested, ReviewVerdictHold} {
		for _, commit := range []string{sha1, sha256} {
			got, ok, err := ParseReviewVerdict(map[string]any{
				ReviewVerdictKey: map[string]any{"verdict": verdict, "commit": commit},
			})
			if err != nil || !ok || got.Verdict != verdict || got.Commit != commit {
				t.Fatalf("ParseReviewVerdict(%q, %q) = %+v, %v, %v", verdict, commit, got, ok, err)
			}
		}
	}

	transferred, ok, err := ParseReviewVerdict(map[string]any{
		ReviewVerdictKey: map[string]any{"verdict": ReviewVerdictTransferred, "commit": sha1, "transfer_to": "agy"},
	})
	if err != nil || !ok || transferred.Verdict != ReviewVerdictTransferred || transferred.TransferTo != "agy" {
		t.Fatalf("transferred verdict = %+v, ok=%v err=%v", transferred, ok, err)
	}

	if commit, ok, err := ParseHandoffCommit(map[string]any{
		HandoffKey: map[string]any{"commit": sha1},
	}); err != nil || !ok || commit != sha1 {
		t.Fatalf("ParseHandoffCommit = %q, %v, %v", commit, ok, err)
	}

	if _, ok, err := ParseReviewVerdict(map[string]any{"other": "value"}); err != nil || ok {
		t.Fatalf("absent review_verdict = ok:%v err:%v", ok, err)
	}

	for _, bad := range []map[string]any{
		{ReviewVerdictKey: "go"},
		{ReviewVerdictKey: map[string]any{"verdict": "approved", "commit": sha1}},
		{ReviewVerdictKey: map[string]any{"verdict": ReviewVerdictGo, "commit": "80ef0901"}},
		{ReviewVerdictKey: map[string]any{"verdict": ReviewVerdictGo, "commit": sha1, "tree": sha1}},
		{ReviewVerdictKey: map[string]any{"Verdict": ReviewVerdictGo, "commit": sha1}},
		{ReviewVerdictKey: map[string]any{"verdict": ReviewVerdictTransferred, "commit": sha1}},
		{ReviewVerdictKey: map[string]any{"verdict": ReviewVerdictTransferred, "commit": sha1, "transfer_to": "user"}},
		{ReviewVerdictKey: map[string]any{"verdict": ReviewVerdictGo, "commit": sha1, "transfer_to": "agy"}},
	} {
		if _, _, err := ParseReviewVerdict(bad); err == nil {
			t.Fatalf("expected error for invalid review_verdict %#v", bad)
		}
	}
}
