package actiongate

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

func TestMain(m *testing.M) {
	testenv.RunWithPrivateHome(m)
}

// The child starts with an original home owned by the parent test. Its
// TestMain must replace that home before newP2Fix writes any fixture records.
func TestFixtureCannotWriteOriginalHome(t *testing.T) {
	const originalEnv = "AMQ_ACTIONGATE_ORIGINAL_HOME"
	original := os.Getenv(originalEnv)
	if original == "" {
		original = t.TempDir()
		cmd := exec.Command(os.Args[0], "-test.run=^TestFixtureCannotWriteOriginalHome$")
		cmd.Env = append(os.Environ(), "HOME="+original, "USERPROFILE="+original, originalEnv+"="+original)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("private-home fixture probe: %v\n%s", err, out)
		}
		return
	}
	before := remoteStoreStamps(t, original)
	newP2Fix(t, "P1 pending dialog bound", p2States()["P1 pending dialog bound"])
	after := remoteStoreStamps(t, original)
	if !reflect.DeepEqual(after, before) {
		t.Fatal("fixture changed the original home's remote store")
	}
}

type remoteStoreStamp struct {
	size, modTime int64
	mode          os.FileMode
}

func remoteStoreStamps(t *testing.T, home string) map[string]remoteStoreStamp {
	t.Helper()
	stamps := map[string]remoteStoreStamp{}
	root := filepath.Join(home, ".amq", "remote")
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		stamps[path] = remoteStoreStamp{size: info.Size(), modTime: info.ModTime().UnixNano(), mode: info.Mode()}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return stamps
}
