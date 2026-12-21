// Package relayurl validates WebSocket relay and link endpoint URLs without
// pulling in any WebSocket or Nostr transport library.
package relayurl

import (
	"errors"
	"fmt"
	"net"
	"net/url"
)

// Validate enforces the transport policy: wss with normal TLS, or ws to a
// loopback address, and never credentials in the URL.
func Validate(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("relay url: %w", err)
	}
	if u.User != nil {
		return errors.New("relay url must not carry userinfo")
	}
	switch u.Scheme {
	case "wss":
		return nil
	case "ws":
		host := u.Hostname()
		if ip := net.ParseIP(host); (ip != nil && ip.IsLoopback()) || host == "localhost" {
			return nil
		}
		return errors.New("relay url: ws:// is allowed only to a loopback host; use wss://")
	default:
		return fmt.Errorf("relay url scheme %q: want wss://", u.Scheme)
	}
}
