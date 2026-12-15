package gatefacts

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/gate"
)

func TestDotDotUsesDeepestExistingAncestor(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, outside := filepath.Join(base, "root"), filepath.Join(base, "outside")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	decide := func(command string) gate.Result {
		t.Helper()
		facts := gate.Facts{Cwd: root, OwnerChannel: "terminal", ToolName: "Bash", Repository: gate.Repository{Worktree: root, ResolvedWorktree: root}}
		facts.ToolInput, _ = json.Marshal(map[string]string{"command": command})
		result, err := gate.Decide(gate.Policy{Enabled: true}, ResolveDirectories(context.Background(), facts))
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	t.Run("missing sub", func(t *testing.T) {
		if result := decide("cd ./sub/.. && rm -f x"); result.Decision != gate.Allow {
			t.Fatalf("missing sub/.. = %+v", result)
		}
	})
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Run("missing new", func(t *testing.T) {
		if result := decide("cd ./sub && cd ../new/.. && rm -f x"); result.Decision != gate.Allow {
			t.Fatalf("missing new/.. = %+v", result)
		}
	})
	t.Run("escape", func(t *testing.T) {
		if result := decide("cd ./sub/missing/../../.. && rm -f x"); result.Decision != gate.Ask {
			t.Fatalf("dot-dot escape = %+v", result)
		}
	})
	if err := os.MkdirAll(filepath.Join(root, "a", "b"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "a", "b"), filepath.Join(root, "logical-link")); err != nil {
		t.Fatal(err)
	}
	t.Run("logical dot-dot climbs out", func(t *testing.T) {
		if result := decide("cd ./logical-link/../.. && rm -f x"); result.Decision != gate.Ask {
			t.Fatalf("logical symlink dot-dot = %+v", result)
		}
	})
	t.Run("logical dot-dot stays inside", func(t *testing.T) {
		if result := decide("cd ./logical-link/.. && rm -f x"); result.Decision != gate.Allow {
			t.Fatalf("logical symlink parent = %+v", result)
		}
	})
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if result := decide("cd -P link/.."); result.Decision != gate.Ask {
		t.Fatalf("physical symlink parent = %+v", result)
	}
	for _, command := range []string{
		"mkdir -p ./link/../evil && rm -rf ./link/../evil/../victim",
		"mkdir -p link/../evil && rm -rf link/../evil/../victim",
		"mkdir -p ./link/../evil && cd -P ./link/../evil && rm -rf ../victim",
		"mkdir -p ./link/../evil && cd ./link/../evil && rm -rf ../victim",
		"ln -s ../outside nl && cd -P ./nl && rm -rf ../victim",
		"ln -s ../outside nl && cd ./nl && rm -rf ../victim",
		"mkdir -p ./a2/../link/../evil && cd -P ./a2/../link/../evil && rm -rf ../victim",
		"mkdir -p ./a2/../link/../evil && rm -rf ./a2/../link/../evil/../victim",
		"mkdir -p ./link/../evil && rm -rf ./link/../evil/../victimdir/y",
		"mkdir -p ./link/../evil && cd -P ./link/../evil && cd -P ../victimdir && rm -rf y",
		"mkdir -p ./link/../evil && cd ./link/../evil && cd ../victimdir && rm -rf y",
	} {
		if result := decide(command); result.Decision != gate.Ask {
			t.Fatalf("missing tail after a link %q = %+v", command, result)
		}
	}
	for _, command := range []string{
		"mkdir -p newdir && cd newdir && make",
		"mkdir -p ./newdir && cd ./newdir && rm -f x",
		"cd ./sub && rm -f ../x",
	} {
		if result := decide(command); result.Decision != gate.Allow {
			t.Fatalf("ordinary missing tail %q = %+v", command, result)
		}
	}
}
