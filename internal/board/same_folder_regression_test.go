package board

import (
	"testing"
)

// Review finding: same-folder projection merged incompatible providers.
func TestSameFolderRepositoriesPreserveIncompatibleProviders(t *testing.T) {
	first := TeamRepository{Name: "products", ProjectRoot: "/srv/products", Harness: "codex", Models: map[string]string{"gpt": "gpt-5.5"}}
	merged := MergeNewTeamRepositories([]TeamRepository{first,
		{Name: "products-pi", ProjectRoot: "/srv/products", Harness: "pi", Models: map[string]string{"fast": "openai/gpt-fast", "smart": "openai/gpt-smart"}},
	})
	if len(merged) != 1 {
		t.Fatalf("compatible roots = %+v", merged)
	}
	view := newTeam([]TeamRepository{first,
		{Name: "products-pi", ProjectRoot: "/srv/products", Harness: "pi", Models: map[string]string{"fast": "openai/gpt-fast", "smart": "openai/gpt-smart"}},
	}, nil)
	if got := view.Repositories[0].LeadModel; got != "gpt-5.5" {
		t.Fatalf("merged lead model = %q, want original root model", got)
	}
	for _, second := range []TeamRepository{
		{Name: "other-base", ProjectRoot: "/srv/products", Base: "refs/heads/main", Harness: "codex", Models: map[string]string{"other": "gpt-other"}},
		{Name: "other-model", ProjectRoot: "/srv/products", Harness: "codex", Models: map[string]string{"gpt": "gpt-other"}},
		{Name: "other-primary-catalog", ProjectRoot: "/srv/products", Harness: "pi", Models: map[string]string{"fast": "gpt-other"}, HarnessModels: map[string]map[string]string{"codex": {"gpt": "gpt-other"}}},
	} {
		got := MergeNewTeamRepositories([]TeamRepository{first, second})
		if len(got) != 2 {
			t.Fatalf("incompatible root %s was merged: %+v", second.Name, got)
		}
	}
}
