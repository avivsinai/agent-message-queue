//go:build !darwin && !linux

package push

import "errors"

func privateRead(string, string, int) ([]byte, error) {
	return nil, errors.New("amq-push requires macOS or Linux")
}
