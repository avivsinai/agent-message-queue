// Package relayurl validates WebSocket relay and link endpoint URLs without
// pulling in any WebSocket or Nostr transport library.
package relayurl

import (
	"errors"
	"fmt"
	"net"
	"net/url"
)

// Validate enforces the relay transport policy: wss with normal TLS, or ws to
// a loopback address, and never credentials in the URL.
func Validate(raw string) error {
	return validate(raw, true)
}

// ValidateSocket enforces the same transport policy with socket/link wording
// (omitting the "relay " prefix).
func ValidateSocket(raw string) error {
	return validate(raw, false)
}

func validate(raw string, relayPrefix bool) error {
	u, err := url.Parse(raw)
	if err != nil {
		if relayPrefix {
			return fmt.Errorf("relay url: %w", err)
		}
		return fmt.Errorf("url: %w", err)
	}
	if u.User != nil {
		if relayPrefix {
			return errors.New("relay url must not carry userinfo")
		}
		return errors.New("url must not carry userinfo")
	}
	switch u.Scheme {
	case "wss":
		return nil
	case "ws":
		host := u.Hostname()
		if ip := net.ParseIP(host); (ip != nil && ip.IsLoopback()) || host == "localhost" {
			return nil
		}
		if relayPrefix {
			return errors.New("relay url: ws:// is allowed only to a loopback host; use wss://")
		}
		return errors.New("ws:// is allowed only to a loopback host; use wss://")
	default:
		if relayPrefix {
			return fmt.Errorf("relay url scheme %q: want wss://", u.Scheme)
		}
		return fmt.Errorf("url scheme %q: want wss://", u.Scheme)
	}
}
