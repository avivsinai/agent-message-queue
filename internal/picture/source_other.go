//go:build !unix

package picture

import "errors"

func sourceSize(string, string) (int, error) {
	return 0, refuse("platform", 1)
}

func readSource(string, string) ([]byte, error) {
	return nil, refuse("platform", 1)
}

func dimensions(string, []byte) (int, int, error) {
	return 0, 0, errors.New("picture dimensions are unavailable on this platform")
}
