// Command amq-push offers opt-in Web Push for requests waiting on the owner.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/avivsinai/agent-message-queue/internal/push"
	"github.com/avivsinai/agent-message-queue/internal/zapfence"
)

func init() { zapfence.Register() }

var version = "dev"

const usage = `Usage:
  amq-push serve --root BASE --origin https://HOST --board-origin https://BOARD [--port 8787]
  amq-push link [--show-secret]
  amq-push status
  amq-push test
  amq-push remove ID
  amq-push --version

Serve behind a private HTTPS proxy. Use link --show-secret only in a private terminal.
Test sends an empty push to all registered browsers.
Remove forgets one browser by its ID from status. Stop serve first.`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	command := os.Args[1]
	fs := flag.NewFlagSet(command, flag.ExitOnError)
	fs.Usage = func() { fmt.Fprintln(os.Stderr, usage) }
	var root, origin, board string
	var port int
	var show bool
	switch command {
	case "--help", "-h", "help":
		fmt.Println(usage)
		return
	case "--version", "version":
		fmt.Println(version)
		return
	case "serve":
		fs.StringVar(&root, "root", "", "base queue directory")
		fs.StringVar(&origin, "origin", "", "private HTTPS origin")
		fs.StringVar(&board, "board-origin", "", "private board HTTPS origin")
		fs.IntVar(&port, "port", 8787, "loopback port")
	case "link":
		fs.BoolVar(&show, "show-secret", false, "print the private subscription link")
	case "status", "test", "remove":
	default:
		fs.Usage()
		os.Exit(2)
	}
	_ = fs.Parse(os.Args[2:])
	args := 0
	if command == "remove" {
		args = 1
	}
	if fs.NArg() != args || command == "serve" && (root == "" || origin == "" || board == "" || port < 1 || port > 65535) {
		fs.Usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	switch command {
	case "serve":
		err = push.Serve(ctx, root, origin, board, port)
	case "remove":
		err = push.Remove(fs.Arg(0))
		if err == nil {
			fmt.Println("Browser removed.")
		}
	default:
		var st *push.Store
		st, err = push.Load()
		if err == nil {
			switch command {
			case "link":
				fmt.Println(st.Link(show))
			case "status":
				fmt.Println(st.Status())
			case "test":
				err = st.Test(ctx)
				if err == nil {
					fmt.Println("Test sent.")
				}
			}
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-push:", err)
		os.Exit(1)
	}
}
