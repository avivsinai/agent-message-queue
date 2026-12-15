//go:build !unix

package main

import "errors"

// startEndpoint is unix-only; elsewhere the owner starts the endpoint.
var startEndpoint = func(root, _ string) error {
	return errors.New("no endpoint is running; start one with `amq-remote up --root " + root + "`")
}

var startCaptureEndpoint = func(root, _, _ string) error {
	return errors.New("owner capture setup is unsupported on this platform; no endpoint was started for " + root)
}
