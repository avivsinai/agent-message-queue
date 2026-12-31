package linkipc

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/avivsinai/agent-message-queue/internal/jsonkeys"
)

const (
	bindingsName  = "bindings.json"
	maxBindings   = 256 << 10
	maxPairs      = 256
	bindingFormat = 1
)

// ErrRevoked is the cause given to an exchange whose binding was removed or
// changed.
var ErrRevoked = errors.New("link binding was removed or changed")

// Slot names the one registered environment that a pair may move.
type Slot struct {
	Name        string `json:"name"`
	Incarnation string `json:"incarnation"`
}

// ScopeConflict identifies an existing service with the same wire address.
type ScopeConflict struct{ Existing Binding }

func (e *ScopeConflict) Error() string {
	b := e.Existing
	return fmt.Sprintf("%s for this transport ID and scope %q is already linked to %s in queue %q; choose a different project or session on both hosts", b.Service, b.Scope, b.Host, b.Root)
}

// Invitation scopes mail and lookup to the same recipients. Only an
// issuer lends relay admission, and only on the explicitly paired relay.
type Invitation struct {
	Relay  string `json:"relay"`
	Issuer bool   `json:"issuer"`
}

// Binding is one local answer to who may use which service for what. It is
// selected locally by ID and service. Only LinkID crosses the network.
type Binding struct {
	// ID names the complete tuple below. A changed tuple has another ID.
	ID      string
	Service Service
	// Only the companion knows both transport identities. Never persist this field.
	LinkID LinkID `json:"-"`
	// TransportID identifies the authenticated transport key.
	TransportID string
	Invitation  Invitation
	// Host is the paired AMQ host.
	Host string
	// Root is the canonical local root, and RootID is the physical identity
	// token of that directory. The adapter checks both on each use.
	Root   string
	RootID string
	// Pairing is the full SHA-256 of the pairing record, in lowercase hex.
	Pairing string
	Scope   string
	// Slot is set for Zap only.
	Slot Slot
}

type outboundKey struct {
	service Service
	id      string
}

type inboundKey struct {
	service     Service
	transportID string
	link        LinkID
}

// Table is one valid, immutable set of bindings.
type Table struct {
	outbound     map[outboundKey]Binding
	inbound      map[inboundKey]Binding
	transportIDs []string
	invitations  map[string]Invitation
}

// Invitation returns the relay policy for this transport, or zero for a manual binding.
func (t *Table) Invitation(id string) Invitation { return t.invitations[id] }

// TransportIDs returns every bound transport ID in order.
func (t *Table) TransportIDs() []string { return slices.Clone(t.transportIDs) }

// Find returns the binding of a paired host for one service, which is how a
// local adapter learns the ID that it asks the companion for.
func (t *Table) Find(service Service, root, host string) (Binding, bool) {
	for _, b := range t.outbound {
		if b.Service == service && b.Root == root && b.Host == host {
			return b, true
		}
	}
	return Binding{}, false
}

type pairEntry struct {
	TransportID string     `json:"transport_id"`
	Invitation  Invitation `json:"invitation,omitzero"`
	Host        string     `json:"host"`
	Root        string     `json:"root"`
	RootID      string     `json:"root_id"`
	Pairing     string     `json:"pairing"`
	Scope       string     `json:"scope"`
	Services    []string   `json:"services"`
	Slot        *Slot      `json:"slot,omitempty"`
}

// ParseBindings validates a local map without opening it for network traffic.
func ParseBindings(data []byte) (*Table, error) {
	return parseBindings(data, "")
}

func parseBindings(data []byte, localID string) (*Table, error) {
	var file struct {
		Version int         `json:"version"`
		Pairs   []pairEntry `json:"pairs"`
	}
	if err := DecodeStrict(data, &file); err != nil {
		return nil, err
	}
	if file.Version != bindingFormat {
		return nil, fmt.Errorf("version is %d, want %d", file.Version, bindingFormat)
	}
	if len(file.Pairs) > maxPairs {
		return nil, fmt.Errorf("%d pairs, at most %d", len(file.Pairs), maxPairs)
	}
	t := &Table{outbound: map[outboundKey]Binding{}, inbound: map[inboundKey]Binding{}, invitations: make(map[string]Invitation)}
	// Host aliases and pairing records are local to one queue.
	type localKey struct{ root, field, value string }
	seen := make(map[localKey]bool)
	for i, pair := range file.Pairs {
		bindings, err := pair.bindings()
		if err != nil {
			return nil, fmt.Errorf("pair %d: %w", i+1, err)
		}
		for _, key := range []localKey{
			{pair.Root, "transport_id", pair.TransportID},
			{pair.Root, "host", pair.Host},
			{pair.Root, "pairing", pair.Pairing},
		} {
			if seen[key] {
				return nil, fmt.Errorf("pair %d: %s %q is used twice in queue %q", i+1, key.field, key.value, pair.Root)
			}
			seen[key] = true
		}
		// Even without our transport key, identical transport IDs and scopes
		// would select the same service on the wire. Refuse before saving.
		link := pair.linkID(localID)
		for _, b := range bindings {
			key := inboundKey{b.Service, b.TransportID, link}
			if old, ok := t.inbound[key]; ok {
				return nil, &ScopeConflict{Existing: old}
			}
			if localID != "" {
				b.LinkID = link
			}
			t.inbound[key] = b
			t.outbound[outboundKey{b.Service, b.ID}] = b
		}
		if old, ok := t.invitations[pair.TransportID]; ok && old != pair.Invitation {
			return nil, fmt.Errorf("pair %d: conflicting invitation policies for one transport", i+1)
		}
		t.invitations[pair.TransportID] = pair.Invitation
		t.transportIDs = append(t.transportIDs, pair.TransportID)
	}
	slices.Sort(t.transportIDs)
	t.transportIDs = slices.Compact(t.transportIDs)
	return t, nil
}

func (p pairEntry) bindings() ([]Binding, error) {
	if err := CheckTransportID(p.TransportID); err != nil {
		return nil, err
	}
	for _, field := range []struct {
		name, value string
	}{{"host", p.Host}, {"root_id", p.RootID}, {"scope", p.Scope}} {
		if !plainWord(field.value) {
			return nil, fmt.Errorf("%s must be 1 to 128 printable characters without spaces", field.name)
		}
	}
	if len(p.Root) > 4096 || !filepath.IsAbs(p.Root) || filepath.Clean(p.Root) != p.Root || strings.ContainsRune(p.Root, 0) {
		return nil, errors.New("root must be a clean absolute path")
	}
	if raw, err := hex.DecodeString(p.Pairing); err != nil || len(raw) != sha256.Size || hex.EncodeToString(raw) != p.Pairing {
		return nil, errors.New("pairing must be the full SHA-256 in lowercase hex")
	}
	if r := p.Invitation.Relay; p.Invitation != (Invitation{}) && (CheckTransportID(r) != nil || r == p.TransportID || !slices.Contains(p.Services, Mail.String())) {
		return nil, errors.New("an invitation needs a distinct relay for a mail binding")
	}
	if len(p.Services) == 0 {
		return nil, errors.New("services is empty")
	}
	var bindings []Binding
	for _, name := range p.Services {
		b := Binding{TransportID: p.TransportID, Invitation: p.Invitation, Host: p.Host, Root: p.Root, RootID: p.RootID, Pairing: p.Pairing, Scope: p.Scope}
		for _, service := range Services() {
			if service.String() == name {
				b.Service = service
			}
		}
		if b.Service == 0 {
			return nil, fmt.Errorf("unknown service %q", name)
		}
		if slices.ContainsFunc(bindings, func(o Binding) bool { return o.Service == b.Service }) {
			return nil, fmt.Errorf("service %q is listed twice", name)
		}
		if b.Service == Zap {
			if p.Slot == nil {
				return nil, errors.New("service \"zap\" needs a slot")
			}
			b.Slot = *p.Slot
		}
		b.ID = b.digest()
		bindings = append(bindings, b)
	}
	if p.Slot != nil {
		if !slices.Contains(p.Services, Zap.String()) {
			return nil, errors.New("slot needs the service \"zap\"")
		}
		if !plainWord(p.Slot.Name) || !plainWord(p.Slot.Incarnation) {
			return nil, errors.New("slot needs a name and an incarnation")
		}
	}
	return bindings, nil
}

// digest names the entire private binding. It never goes to another host.
func (b Binding) digest() string {
	fields := []string{"amq link binding 1", b.Service.String(), b.TransportID, b.Host, b.Root, b.RootID,
		b.Pairing, b.Scope, b.Slot.Name, b.Slot.Incarnation}
	if b.Invitation.Relay != "" {
		fields = append(fields, b.Invitation.Relay, fmt.Sprint(b.Invitation.Issuer))
	}
	sum := digestFields(fields...)
	return hex.EncodeToString(sum[:])
}

// LinkID selects a shared scope within one authenticated peer and service.
// It conveys no authority and contains no local path, host alias or pairing.
type LinkID [sha256.Size]byte

func (p pairEntry) linkID(localID string) LinkID {
	first, second := localID, p.TransportID
	if second < first {
		first, second = second, first
	}
	project, session, named := strings.Cut(p.Scope, "/")
	kind := "project"
	if named {
		kind = "session"
	}
	return digestFields("amq link id 1", first, second, kind, project, session)
}

func digestFields(fields ...string) [sha256.Size]byte {
	h := sha256.New()
	for _, field := range fields {
		var size [4]byte
		binary.BigEndian.PutUint32(size[:], uint32(len(field)))
		h.Write(size[:])
		h.Write([]byte(field))
	}
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return sum
}

func plainWord(s string) bool {
	return len(s) >= 1 && len(s) <= 128 && !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r > '~' })
}

const base58 = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

// ed25519PeerID is the fixed start of an Ed25519 libp2p peer ID without its
// leading zero byte: identity multihash, 36 bytes, key type 1, 32 bytes of key.
var ed25519PeerID = []byte{0x24, 0x08, 0x01, 0x12, 0x20}

// CheckTransportID accepts the one text form of an Ed25519 libp2p peer ID. It keeps
// the transport library out of the programs that only read the bindings.
func CheckTransportID(id string) error {
	n := new(big.Int)
	if len(id) != 52 || id[0] != '1' {
		return errors.New("invalid Ed25519 transport ID")
	}
	for i := 1; i < len(id); i++ {
		digit := strings.IndexByte(base58, id[i])
		if digit < 0 {
			return errors.New("invalid Ed25519 transport ID")
		}
		n.Add(n.Mul(n, big.NewInt(58)), big.NewInt(int64(digit)))
	}
	if raw := n.Bytes(); len(raw) != len(ed25519PeerID)+32 || !bytes.HasPrefix(raw, ed25519PeerID) {
		return errors.New("invalid Ed25519 transport ID")
	}
	return nil
}

// DecodeStrict decodes one JSON object and refuses unknown fields, duplicate
// keys and trailing data.
func DecodeStrict(data []byte, into any) error {
	policy := jsonkeys.JSONKeyPolicy{
		Path: "$", ObjectOnly: true, FoldKey: strings.ToLower,
		DuplicateKey: func(path *jsonkeys.JSONKeyPath, key string) error {
			return fmt.Errorf("duplicate key %s.%s", path, key)
		},
	}
	if err := jsonkeys.WalkJSONKeys(json.NewDecoder(bytes.NewReader(data)), policy); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("data after the JSON object")
	}
	return nil
}

// Registry holds the current bindings and the exchanges that depend on them.
type Registry struct {
	localID string
	warn    func(error)
	// loading keeps two reads of the file from publishing out of order.
	loading sync.Mutex
	last    string

	// mu guards the table and the grants. No callback and no I/O runs under it.
	mu     sync.Mutex
	table  *Table
	grants map[*Grant]struct{}
}

// Grant is one exchange's hold on one binding.
type Grant struct {
	Binding  Binding
	revoke   context.CancelCauseFunc
	registry *Registry
}

// OpenRegistry reads the bindings file of this user. A missing file binds
// nothing. warn receives each later problem once, including a deletion.
// The companion supplies its own transport ID. Local adapters leave it empty.
func OpenRegistry(localID string, warn func(error)) (*Registry, error) {
	r := NewRegistry(nil)
	r.localID = localID
	if _, err := r.Snapshot(); err != nil {
		return nil, err
	}
	r.warn = warn
	return r, nil
}

// NewRegistry starts with no grants. A long-running service can call
// Reload even if the initial file is unreadable.
func NewRegistry(warn func(error)) *Registry {
	// Absence on the first read is normal. A later loss is a change.
	return &Registry{warn: warn, last: bindingsError(errMissing).Error(), table: &Table{}, grants: map[*Grant]struct{}{}}
}

// errMalformed marks a trusted file with invalid content. The last good
// bindings stay in force for it. Any other failure binds nothing.
var errMalformed = errors.New("malformed")

var errMissing = errors.New("file is missing")

func bindingsError(err error) error {
	dir, dirErr := Dir()
	if dirErr != nil {
		return fmt.Errorf("%s: %w", bindingsName, err)
	}
	return fmt.Errorf("%s: %w", filepath.Join(dir, bindingsName), err)
}

// ReadBindings reads a single validated version without creating any files.
func ReadBindings() (*Table, error) {
	table, err := readBindings("")
	if errors.Is(err, errMissing) {
		return &Table{}, nil
	}
	return table, err
}

func readBindings(localID string) (*Table, error) {
	data, err := ReadPrivate(bindingsName, maxBindings)
	if err != nil {
		return nil, bindingsError(err)
	}
	if data == nil {
		return nil, bindingsError(errMissing)
	}
	table, err := parseBindings(data, localID)
	if err != nil {
		return nil, bindingsError(fmt.Errorf("%w: %w", errMalformed, err))
	}
	return table, nil
}

// Reload publishes the current file. It keeps the last good bindings for a
// malformed file and drops all of them for one that is missing or untrusted.
func (r *Registry) Reload() {
	_, _ = r.Snapshot()
}

// Snapshot reloads the registry and returns the table now in force and
// the read error, if any. A refused edit can leave a usable table.
func (r *Registry) Snapshot() (*Table, error) {
	r.loading.Lock()
	defer r.loading.Unlock()
	table, err := readBindings(r.localID)
	problem := ""
	if err != nil {
		problem = err.Error()
	}
	changed := problem != r.last
	r.last = problem
	if changed && err != nil && r.warn != nil {
		r.warn(err)
	}
	if err != nil {
		if errors.Is(err, errMalformed) {
			return r.Table(), err
		}
		table = &Table{}
		if errors.Is(err, errMissing) {
			err = nil // no bindings configured
		}
	}
	r.replace(table)
	return table, err
}

func (r *Registry) replace(table *Table) {
	var lost []*Grant
	r.mu.Lock()
	r.table = table
	for g := range r.grants {
		// The ID covers the whole tuple, so an equal ID is an equal binding.
		if _, ok := table.outbound[outboundKey{g.Binding.Service, g.Binding.ID}]; !ok {
			lost = append(lost, g)
			delete(r.grants, g)
		}
	}
	r.mu.Unlock()
	for _, g := range lost {
		g.revoke(ErrRevoked)
	}
}

// Table returns the bindings in force.
func (r *Registry) Table() *Table {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.table
}

// Outbound finds the binding that a local adapter names. In the same step it
// registers revoke, which is called with ErrRevoked if the binding is later
// removed or changed. It returns RefusalBinding for an unknown one. The caller
// must Release the grant.
func (r *Registry) Outbound(service Service, id string, revoke context.CancelCauseFunc) (*Grant, error) {
	r.Reload()
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.table.outbound[outboundKey{service, id}]
	return r.grant(b, ok, revoke)
}

// Inbound finds the binding of an authenticated transport peer and otherwise
// works as Outbound does.
func (r *Registry) Inbound(service Service, transportID string, link LinkID, revoke context.CancelCauseFunc) (*Grant, error) {
	if r.localID == "" {
		return nil, RefusalBinding
	}
	r.Reload()
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.table.inbound[inboundKey{service, transportID, link}]
	return r.grant(b, ok, revoke)
}

func (r *Registry) grant(b Binding, ok bool, revoke context.CancelCauseFunc) (*Grant, error) {
	if !ok {
		return nil, RefusalBinding
	}
	g := &Grant{Binding: b, revoke: revoke, registry: r}
	r.grants[g] = struct{}{}
	return g, nil
}

// Release ends the hold. It may be called more than once.
func (g *Grant) Release() {
	g.registry.mu.Lock()
	defer g.registry.mu.Unlock()
	delete(g.registry.grants, g)
}
