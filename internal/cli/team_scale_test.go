package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/team"
)

func TestTeamScalePreviewAndApply(t *testing.T) {
	base, record := teamCLIFixture(t, "alpha", team.OriginLaunched)
	t.Setenv(envRoot, base)
	child := filepath.Join(base, "alpha")
	root := openDeliveryRootForCLITest(t, child)
	lease, err := launch.AcquireLease(root, "")
	if err != nil {
		t.Fatal(err)
	}
	binding := launch.BindingRecord{
		Version: 1, Backend: "tmux", HostIdentity: "host", InstanceIdentity: "instance",
		Profile: "alpha", LaunchNonce: lease.LaunchNonce(),
		Resources: launch.ResourceIdentitySet{Version: 1, Resources: []launch.ResourceIdentity{{Agent: "alpha-1", OpaqueID: "pane"}}},
	}
	if err := launch.WriteBinding(root, lease, binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	input := fmt.Sprintf(`{"session":"alpha","subject_digest":%q,"observed":%q,"review":{"k_r":3,"q":1,"p":1},"headroom":{"a":[1]},"seats":[{"handle":"alpha-1","account":"a","status":"idle","free":1}],"ready":[]}`, record.SubjectDigest, time.Now().UTC().Format(time.RFC3339Nano))
	path := filepath.Join(child, "extensions", "amq-team", "scale.json")
	for _, mode := range []string{"--plan", "--apply"} {
		restore := withStdin(t, input)
		out, err := captureStdout(t, func() error { return runTeam([]string{"scale", mode, "--json"}) })
		restore()
		if err != nil || !strings.Contains(out, `"f": 1`) {
			t.Fatalf("%s: %s %v", mode, out, err)
		}
		info, err := os.Stat(path)
		if mode == "--plan" && !os.IsNotExist(err) {
			t.Fatal("preview changed state")
		}
		if mode == "--apply" && (err != nil || info.Mode().Perm() != 0600) {
			t.Fatalf("checkpoint %v %v", info, err)
		}
	}
}
