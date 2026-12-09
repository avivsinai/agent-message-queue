//go:build !darwin

package launch

import "errors"

func cmuxSocketGeneration(string) (string, error) {
	return "", errors.New("cmux server process identity requires macOS")
}
