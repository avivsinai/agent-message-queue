package main

import (
	"flag"
	"fmt"
	"net"
	"strconv"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/loginservice"
)

// serveNetwork is where the page is reachable: its loopback port and the one
// extra origin of a local HTTPS proxy. The listener is always loopback.
type serveNetwork struct {
	port               int
	proxyOrigin        string
	portSet, originSet bool
}

func (n *serveNetwork) register(flags *flag.FlagSet) {
	flags.IntVar(&n.port, "port", 0, "localhost port of the page; 0 picks a free port at each start")
	flags.StringVar(&n.proxyOrigin, "proxy-origin", "", "one https://host[:port] on which a local HTTPS proxy serves the page")
}

func (n *serveNetwork) visit(flags *flag.FlagSet) {
	flags.Visit(func(f *flag.Flag) {
		n.portSet = n.portSet || f.Name == "port"
		n.originSet = n.originSet || f.Name == "proxy-origin"
	})
}

func (n *serveNetwork) set() bool { return n.portSet || n.originSet }

func (n *serveNetwork) validate() error {
	if n.port < 0 || n.port > 65535 {
		return fmt.Errorf("--port %d is not a port", n.port)
	}
	origin, err := board.ParseProxyOrigin(n.proxyOrigin)
	if err != nil {
		return fmt.Errorf("--proxy-origin %q: %w", n.proxyOrigin, err)
	}
	n.proxyOrigin = origin
	return nil
}

// over returns the serve arguments of n; a flag that was not given keeps the
// installed value.
func (n serveNetwork) over(installed []string) []string {
	port, origin := "", ""
	for i := 0; i+1 < len(installed); i += 2 {
		if installed[i] == "--port" {
			port = installed[i+1]
		} else {
			origin = installed[i+1]
		}
	}
	if n.portSet {
		port = ""
		if n.port != 0 {
			port = strconv.Itoa(n.port)
		}
	}
	if n.originSet {
		origin = n.proxyOrigin
	}
	var args []string
	if port != "" {
		args = append(args, "--port", port)
	}
	if origin != "" {
		args = append(args, "--proxy-origin", origin)
	}
	return args
}

// installedServeNetwork returns the address arguments of an installed page unit.
func installedServeNetwork(inst loginservice.Installed) []string {
	var args []string
	for _, name := range []string{"--port", "--proxy-origin"} {
		for i, arg := range inst.Args {
			if arg == name && i+1 < len(inst.Args) {
				args = append(args, name, inst.Args[i+1])
				break
			}
		}
	}
	return args
}

func listenServe(port int) (net.Listener, error) {
	return net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
}
