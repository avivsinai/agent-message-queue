//go:build !linux

package selfupgrade

import "path/filepath"

func captureRunningImage(path, embeddedVersion string) (string, ImageEvidence, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", ImageEvidence{}, err
	}
	resolved, err = canonicalControllerPath(resolved)
	if err != nil {
		return "", ImageEvidence{}, err
	}
	evidence, err := CaptureImageEvidence(resolved, embeddedVersion)
	return resolved, evidence, err
}
