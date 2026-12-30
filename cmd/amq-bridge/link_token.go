package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
)

const joinPrefix = "amq-join1."

var errInvite = errors.New("invalid, spent or expired invitation. Check both clocks. Ask the server owner to check who joined before sending a new invitation privately")

// The whole canonical token is the bearer credential. Never format a
// credential, decode failure or application frame into a diagnostic.
type invitation struct {
	Server  linkOffer `json:"server"`
	Allow   string    `json:"allow"`
	Laptop  string    `json:"laptop"`
	Expires int64     `json:"expires"`
	Seed    []byte    `json:"seed"`
}

func checkSeats(seats string) error {
	names := strings.Split(seats, ",")
	if err := (setupState{fresh: true}).validateRecipients(names); err != nil {
		return err
	}
	slices.Sort(names)
	if len(slices.Compact(names)) != len(names) {
		return errors.New("each recipient must be listed once")
	}
	return nil
}

func (i invitation) encode() (string, error) {
	data, err := json.Marshal(i)
	if err != nil {
		return "", errInvite
	}
	token := joinPrefix + base64.RawURLEncoding.EncodeToString(data)
	clear(data)
	if len(token) > maxOfferLine {
		return "", errors.New("invitation too long for one terminal line; shorten the route, project or seat list")
	}
	return token, nil
}

func newInvitation(server linkOffer, allow, laptop string, now time.Time) (string, linkipc.PairOpen, error) {
	if checkSeats(allow) != nil || checkSeats(laptop) != nil {
		return "", linkipc.PairOpen{}, errInvite
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", linkipc.PairOpen{}, err
	}
	i := invitation{Server: server, Allow: allow, Laptop: laptop, Expires: now.Add(linkipc.PairLifetime).Unix(), Seed: key.Seed()}
	text, err := i.encode()
	clear(key)
	clear(i.Seed)
	return text, linkipc.PairOpen{Local: server.TransportID, Expires: i.Expires, GuestPublic: pub}, err
}

func parseInvitation(token string, now time.Time) (invitation, error) {
	raw, ok := strings.CutPrefix(token, joinPrefix)
	if !ok || len(token) > maxOfferLine {
		return invitation{}, errInvite
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	defer clear(data)
	var i invitation
	if err != nil || linkipc.DecodeStrict(data, &i) != nil || len(i.Seed) != ed25519.SeedSize || i.Server.Relay == nil || len(i.Server.Direct) != 0 ||
		checkSeats(i.Allow) != nil || checkSeats(i.Laptop) != nil || i.Expires <= now.Unix() || i.Expires > now.Add(linkipc.PairLifetime).Unix() {
		return invitation{}, errInvite
	}
	canonical, err := i.encode()
	if err != nil || canonical != token {
		return invitation{}, errInvite
	}
	text, err := i.Server.encode()
	if err != nil {
		return invitation{}, errInvite
	}
	if _, _, err := parseOffer(text); err != nil {
		return invitation{}, errInvite
	}
	return i, nil
}

type joinRequest struct {
	Token string
	Offer string
}

// Each invite command accepts a single frame. A failed attempt also burns
// the slot. All fields, including both seat lists and the expiry, are bound
// to the bytes shown by the issuer.
func checkJoin(frame []byte, want [sha256.Size]byte) (string, error) {
	var r joinRequest
	if linkipc.DecodeStrict(frame, &r) != nil {
		return "", errInvite
	}
	got := sha256.Sum256([]byte(r.Token))
	if subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
		return "", errInvite
	}
	return r.Offer, nil
}
