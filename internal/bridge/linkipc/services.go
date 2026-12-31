package linkipc

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
)

// Bindings lists the locally authorized routes for service in transport ID order.
// The returned values do not grant a live stream. Use Outbound for that.
func (t *Table) Bindings(service Service) []Binding {
	var result []Binding
	for _, b := range t.outbound {
		if b.Service == service {
			result = append(result, b)
		}
	}
	slices.SortFunc(result, func(a, b Binding) int {
		if a.TransportID == b.TransportID {
			return strings.Compare(a.Root, b.Root)
		}
		return strings.Compare(a.TransportID, b.TransportID)
	})
	return result
}

// ErrBindingConflict requires an explicit unlink before a different
// identity or scope can replace an entry at this path.
var ErrBindingConflict = errors.New("different root identity, key, pairing or scope")

// TransportIDConflict names the host already using a proposed transport ID.
// Malformed saved entries are still reported by their file position.
type TransportIDConflict struct{ Host string }

func (e *TransportIDConflict) Error() string {
	return fmt.Sprintf("the transport ID is already linked to %s", e.Host)
}

type pairFile struct {
	Version int         `json:"version"`
	Pairs   []pairEntry `json:"pairs"`
}

func readPairs() (pairFile, error) {
	file := pairFile{Version: bindingFormat, Pairs: []pairEntry{}}
	data, err := ReadPrivate(bindingsName, maxBindings)
	if err != nil {
		return file, bindingsError(err)
	}
	if data != nil {
		if _, err := ParseBindings(data); err != nil {
			return file, bindingsError(err)
		}
		if err := json.Unmarshal(data, &file); err != nil {
			return file, err
		}
	}
	return file, nil
}

func (f pairFile) encode() (name string, body []byte, err error) {
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return "", nil, err
	}
	data = append(data, '\n')
	if len(data) > maxBindings {
		return "", nil, errors.New("link bindings exceed the size limit")
	}
	if _, err = ParseBindings(data); err != nil {
		return "", nil, err
	}
	return bindingsName, data, nil
}

// RefreshRootID returns the private map with the identity that the queue
// at root has now. A mount can give its volume another device number, and
// the companion finds the service socket of a queue by the recorded token.
// The adapter decides with same whether a recorded root is still that
// queue. The caller owns the map lock. A nil body means that nothing changed.
func RefreshRootID(root, live string, same func(root, id string) bool) (name string, body []byte, err error) {
	file, err := readPairs()
	if err != nil {
		return "", nil, err
	}
	changed := false
	for i := range file.Pairs {
		p := &file.Pairs[i]
		if p.Root == root && p.RootID != live && same(p.Root, p.RootID) {
			p.RootID, changed = live, true
		}
	}
	if !changed {
		return "", nil, nil
	}
	return file.encode()
}

// EditServices reads the private map and returns the validated replacement
// for one host. The adapter decides with same whether a recorded root is the
// queue of b, also after a move. The caller owns the map lock through atomic
// replacement. A nil body means that the operation made no change.
func EditServices(b Binding, enable bool, same func(root, id string) bool) (name string, body []byte, err error) {
	file, err := readPairs()
	if err != nil {
		return "", nil, err
	}
	if enable {
		for _, p := range file.Pairs {
			if p.Root == b.Root && p.TransportID == b.TransportID && p.Host != b.Host {
				return "", nil, &TransportIDConflict{Host: p.Host}
			}
		}
	}
	pos := slices.IndexFunc(file.Pairs, func(p pairEntry) bool { return p.Root == b.Root && p.Host == b.Host })
	if pos < 0 {
		// A move can leave only the old path. Never take a binding from
		// another physical queue just because it uses the same alias.
		pos = slices.IndexFunc(file.Pairs, func(p pairEntry) bool { return p.Host == b.Host && same(p.Root, p.RootID) })
	}
	if pos < 0 {
		if !enable {
			return "", nil, nil
		}
		file.Pairs = append(file.Pairs, pairEntry{Host: b.Host, TransportID: b.TransportID, Invitation: b.Invitation, Root: b.Root, RootID: b.RootID, Pairing: b.Pairing, Scope: b.Scope})
		pos = len(file.Pairs) - 1
	}
	p := &file.Pairs[pos]
	if p.Root != b.Root {
		// A move preserves the physical identity. Only explicit unlink
		// can retire the old path, and only once that path is gone.
		if _, err := os.Lstat(p.Root); !errors.Is(err, os.ErrNotExist) {
			return "", nil, fmt.Errorf("link to %s belongs to a different root %q; remove the link in that queue first", b.Host, p.Root)
		}
		if enable {
			return "", nil, fmt.Errorf("the linked queue moved from %q: %w", p.Root, ErrBindingConflict)
		}
	}
	if !enable && p.Slot != nil {
		return "", nil, fmt.Errorf("link to %s at %q also serves zap slot %q; remove the slot binding first to release the shared key and root", b.Host, p.Root, p.Slot.Name)
	}
	// Recreating a queue cannot silently transfer trust to its new
	// identity. Explicit removal at the same path must still work.
	if enable && (!same(p.Root, p.RootID) || p.TransportID != b.TransportID || p.Pairing != b.Pairing || p.Scope != b.Scope) {
		return "", nil, ErrBindingConflict
	}
	if enable && b.Invitation != (Invitation{}) && b.Invitation != p.Invitation {
		return "", nil, ErrBindingConflict
	}
	before := len(p.Services)
	for _, service := range []Service{Mail, Who} {
		name := service.String()
		index := slices.Index(p.Services, name)
		if enable && index < 0 {
			p.Services = append(p.Services, name)
		} else if !enable && index >= 0 {
			p.Services = slices.Delete(p.Services, index, index+1)
		}
	}
	if before == len(p.Services) {
		return "", nil, nil
	}
	if len(p.Services) == 0 {
		file.Pairs = slices.Delete(file.Pairs, pos, pos+1)
	}
	return file.encode()
}
