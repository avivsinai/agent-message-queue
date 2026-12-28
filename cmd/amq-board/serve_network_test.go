package main

import (
	"flag"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/loginservice"
)

func TestServiceReinstallKeepsServeAddress(t *testing.T) {
	const origin = "https://mac.example.ts.net"
	installed := installedServeNetwork(loginservice.Installed{Args: []string{"serve", "--session", "s", "--port", "8765", "--proxy-origin", origin}})
	for _, tc := range []struct{ flags, want string }{
		{"", "--port 8765 --proxy-origin " + origin},
		{"--port 9000", "--port 9000 --proxy-origin " + origin},
		{"--port 0 --proxy-origin=", ""},
	} {
		var network serveNetwork
		flags := flag.NewFlagSet("install", flag.ContinueOnError)
		network.register(flags)
		if err := flags.Parse(strings.Fields(tc.flags)); err != nil {
			t.Fatal(err)
		}
		network.visit(flags)
		if got := strings.Join(network.over(installed), " "); got != tc.want {
			t.Errorf("install %q = %q, want %q", tc.flags, got, tc.want)
		}
	}
}
