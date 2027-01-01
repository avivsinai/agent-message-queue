//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/libp2p/go-libp2p/gologshim"

	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
)

func command(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	// The library's own log can carry peer addresses and remote text.
	gologshim.SetDefaultHandler(slog.DiscardHandler)
	if len(args) == 0 {
		return fmt.Errorf("%w: no command", errUsage)
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	say := newReporter(stderr)
	switch args[0] {
	case "up":
		if err := parse(flags, args[1:]); err != nil {
			return err
		}
		return runMember(ctx, say)
	case "pair":
		if err := parse(flags, args[1:]); err != nil {
			return err
		}
		return runPair(ctx, os.Stdin, stdout)
	case "relay":
		config := flags.String("config", "", "relay configuration file")
		if err := parse(flags, args[1:]); err != nil {
			return err
		}
		if *config == "" {
			return fmt.Errorf("%w: relay needs --config FILE", errUsage)
		}
		path, err := filepath.Abs(*config)
		if err != nil {
			return err
		}
		return runRelay(ctx, path, say)
	case "status":
		config := flags.String("config", "", "relay configuration file")
		jsonOut := flags.Bool("json", false, "output status as JSON")
		requirePQC := flags.Bool("require-pqc", false, "fail unless live connections negotiated post-quantum TLS")
		if err := parse(flags, args[1:]); err != nil {
			return err
		}
		return runStatus(*config, *jsonOut, *requirePQC, stdout)
	case "identity":
		create := flags.Bool("new", false, "create the identity file")
		file := flags.String("file", "", "identity file")
		if err := parse(flags, args[1:]); err != nil {
			return err
		}
		path := *file
		if path == "" {
			dir, err := linkipc.Dir()
			if err != nil {
				return err
			}
			path = filepath.Join(dir, identityName)
		}
		path, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		if *create {
			if err := createIdentity(path); err != nil {
				return err
			}
		}
		_, id, err := loadIdentity(path)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(stdout, id)
		return nil
	default:
		return fmt.Errorf("%w: unknown command %q", errUsage, args[0])
	}
}

func parse(flags *flag.FlagSet, args []string) error {
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		return err
	} else if err != nil {
		return fmt.Errorf("%w: %v", errUsage, err)
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("%w: unexpected argument %q", errUsage, flags.Arg(0))
	}
	return nil
}
