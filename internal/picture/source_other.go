//go:build !unix

package picture

import "errors"

func readSource(string, string) ([]byte, error) {
	return nil, refuse("platform", 1)
}

func dimensions(string, []byte) (int, int, int64, error) {
	return 0, 0, 0, errors.New("picture dimensions are unavailable on this platform")
}
