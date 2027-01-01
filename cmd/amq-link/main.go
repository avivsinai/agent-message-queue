// Command amq-link carries exchanges between two paired AMQ hosts over one
// encrypted connection, directly or through one private relay. It moves opaque
// bytes for local adapters and never opens a queue or reads a message.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

var version = "dev"

const usage = `usage:
  amq-link up                              run the companion of this user
  amq-link pair                            exchange a pairing request with the local bridge
  amq-link relay --config FILE             run a private relay on a server
  amq-link status [--config FILE] [--json] [--require-pqc]
                                           inspect local companion or relay status
  amq-link identity [--new] [--file FILE]  show or create a transport identity
  amq-link --version
`

// errUsage marks a wrong command line.
var errUsage = errors.New("usage")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 {
		switch args[0] {
		case "--version", "version":
			_, _ = fmt.Fprintln(stdout, "amq-link", version)
			return exitcode.ExitSuccess
		case "--help", "-h", "help":
			_, _ = fmt.Fprint(stdout, usage)
			return exitcode.ExitSuccess
		}
	}
	err := command(ctx, args, stdout, stderr)
	var silent *exitcode.SilentExitError
	switch {
	case err == nil:
		return exitcode.ExitSuccess
	case errors.As(err, &silent):
		return silent.Code
	case errors.Is(err, flag.ErrHelp):
		_, _ = fmt.Fprint(stdout, usage)
		return exitcode.ExitSuccess
	case errors.Is(err, errUsage):
		_, _ = fmt.Fprintf(stderr, "amq-link: %v\n%s", err, usage)
		return exitcode.ExitUsage
	default:
		_, _ = fmt.Fprintf(stderr, "amq-link: %v\n", err)
		return exitcode.ExitError
	}
}
