//go:build !darwin && !linux

package linkipc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"runtime"
)

// ErrNoListener reports that nothing listens on a local link socket.
var ErrNoListener = errors.New("nothing listens on the local link socket")

var errSystem = fmt.Errorf("local link sockets on %s: %w", runtime.GOOS, errors.ErrUnsupported)

// Listener is one local link socket. This system has none.
type Listener struct{}

func (*Listener) Accept() (*Pending, error) { return nil, errSystem }
func (*Listener) Close() error              { return nil }

// Dir reports that this system has no link directory.
func Dir() (string, error) { return "", errSystem }

// CheckServicePaths reports that this system has no local sockets.
func CheckServicePaths() error { return errSystem }

// ReadPrivate reports that this system has no link files.
func ReadPrivate(string, int) ([]byte, error) { return nil, errSystem }

func dialSocket(context.Context, string) (net.Conn, error) { return nil, errSystem }
func listen(string) (*Listener, error)                     { return nil, errSystem }
