//go:build linux

package selfupgrade

import (
	"os"
	"path/filepath"
)

// os.Executable already supplies the kernel-resolved name on Linux. Do not
// evaluate or stat that pathname: after replacement or removal it is advisory
// naming, whereas /proc/self/exe still identifies this process's inode.
func captureRunningImage(path, embeddedVersion string) (string, ImageEvidence, error) {
	path = filepath.Clean(path)
	file, err := os.Open("/proc/self/exe")
	if err != nil {
		return "", ImageEvidence{}, err
	}
	defer func() { _ = file.Close() }()
	evidence, err := CaptureImageEvidenceFromOpenFile(file, path, embeddedVersion, ImageMethodPathnameObserved)
	return path, evidence, err
}
