//go:build darwin || linux

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestCheckSharedSeatAddProjectRefusesSameProject(t *testing.T) {
	base := t.TempDir()
	project := filepath.Join(base, "project")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	otherPath := filepath.Join(base, "other")
	if err := fsq.EnsureRootDirs(otherPath); err != nil {
		t.Fatal(err)
	}
	root := openSeatAddCLIRoot(t, otherPath)
	defer func() { _ = root.Close() }()
	ticket := launch.ExecutionTicket{
		Version: launch.ExecutionTicketVersion, Handle: "other-1", LaunchNonce: "11111111-1111-4111-8111-111111111111",
		Mode: launch.AdapterModeMint, Provider: "claude", State: launch.ExecutionPending, ProjectRoot: project, ProjectIdentity: "project",
		SessionRoot: otherPath, SessionIdentity: "session", Cwd: project, CwdIdentity: "cwd",
		ProviderExecutable: "/provider", ProviderExecutableIdentity: "provider", AMQExecutable: "/amq",
		AMQExecutableIdentity: "amq", EnvDigest: "sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a", TargetArgv: []string{"provider"},
	}
	data, err := json.Marshal(ticket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic("meta/launch/executions", "other-1.json", data, 0o600); err != nil {
		t.Fatal(err)
	}
	err = checkSharedSeatAddProject(root, "other", project)
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "other") {
		t.Fatalf("shared project refusal = %v", err)
	}
}
