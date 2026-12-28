package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
)

// Keep a paste shorter than the canonical terminal input buffer on macOS.
const (
	offerPrefix  = "amq-link1."
	maxOfferLine = 1000
)

// No part of this record can name a local file, listener or recipient.
// The scope is an assertion to compare with our own, never a selector.
type linkOffer struct {
	Bridge      string               `json:"bridge"`
	TransportID string               `json:"transport_id"`
	Project     string               `json:"project"`
	Session     string               `json:"session,omitempty"`
	Direct      []string             `json:"direct,omitempty"`
	Relay       *linkipc.PublicRelay `json:"relay,omitempty"`
}

func (o linkOffer) encode() (string, error) {
	data, err := json.Marshal(o)
	if err != nil {
		return "", err
	}
	// Damage detection only. The owners authenticate both lines together.
	sum := sha256.Sum256(data)
	text := offerPrefix + base64.RawURLEncoding.EncodeToString(append(sum[:], data...))
	if len(text) > maxOfferLine {
		return "", errors.New("offer too long for one terminal line; use a shorter public route or project")
	}
	return text, nil
}

var errInvalidOffer = errors.New("invalid or incomplete public offer; paste one complete " + offerPrefix + " line")

func parseOffer(text string) (linkOffer, xferv3.Line, error) {
	var o linkOffer
	raw, ok := strings.CutPrefix(text, offerPrefix)
	if len(text) > maxOfferLine {
		return o, xferv3.Line{}, errInvalidOffer
	}
	if !ok {
		prefix, _, dot := strings.Cut(text, ".")
		version, link := strings.CutPrefix(prefix, "amq-link")
		if link && dot && version != "" && strings.Trim(version, "0123456789") == "" {
			return o, xferv3.Line{}, errors.New("the other computer uses a different setup format. Install the same AMQ release on both computers and run setup again")
		}
		return o, xferv3.Line{}, errInvalidOffer
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	if err != nil || len(data) <= sha256.Size {
		return o, xferv3.Line{}, errInvalidOffer
	}
	sum := sha256.Sum256(data[sha256.Size:])
	if !bytes.Equal(data[:sha256.Size], sum[:]) || linkipc.DecodeStrict(data[sha256.Size:], &o) != nil {
		return o, xferv3.Line{}, errInvalidOffer
	}
	canonical, err := o.encode()
	if err != nil || canonical != text || linkipc.CheckTransportID(o.TransportID) != nil {
		return o, xferv3.Line{}, errInvalidOffer
	}
	line, err := xferv3.ParseLine(o.Bridge)
	if err != nil || line.X25519 == ([32]byte{}) {
		return o, xferv3.Line{}, errInvalidOffer
	}
	host, generation, pub, err := bridge.ParsePublicIdentity([]byte(line.Record))
	if err != nil || host != line.Host.String() {
		return o, xferv3.Line{}, errInvalidOffer
	}
	expected, err := xferv3.FormatLine(line.Host, bridge.PublicRecord(host, generation, pub), "", line.X25519)
	if err != nil || expected != o.Bridge {
		return o, xferv3.Line{}, errInvalidOffer
	}
	if err := o.checkRoute(); err != nil {
		return o, xferv3.Line{}, errInvalidOffer
	}
	return o, line, nil
}

func (o linkOffer) checkRoute() error {
	if len(o.Direct) == 0 && o.Relay == nil {
		return errors.New("supply a direct address or a relay")
	}
	if len(o.Direct) > linkipc.MaxDirect {
		return fmt.Errorf("at most %d direct addresses", linkipc.MaxDirect)
	}
	seen := map[string]bool{}
	for _, text := range o.Direct {
		host, _, err := linkipc.SplitHostPort(text)
		if err != nil {
			return err
		}
		if ip, err := netip.ParseAddr(host); err == nil && (ip.IsUnspecified() || ip.IsMulticast()) {
			return errors.New("give an address the other host can reach, not a wildcard or multicast address")
		}
		if seen[text] {
			return errors.New("duplicate direct address")
		}
		seen[text] = true
	}
	if o.Relay != nil {
		if strings.ContainsAny(o.Relay.URL, "?#%") || o.Relay.TransportID == o.TransportID {
			return errors.New("invalid public relay route")
		}
		if _, _, err := o.Relay.Endpoint(); err != nil {
			return err
		}
	}
	return nil
}

// Sort the complete canonical offers, never the abbreviated fingerprints.
// Each contains the exact public pairing record and exchange key.
func setupFingerprint(a, b string) string {
	if b < a {
		a, b = b, a
	}
	return xferv3.Fingerprint(sha256.Sum256([]byte("amq-link-setup/1\n" + a + "\n" + b)))
}
