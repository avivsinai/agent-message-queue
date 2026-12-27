package linkipc

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// Bindings lists the locally authorized routes for service in peer order.
// The returned values do not grant a live stream. Use Outbound for that.
func (t *Table) Bindings(service Service) []Binding {
	var result []Binding
	for _, peer := range t.peers {
		if b, ok := t.inbound[inboundKey{service, peer}]; ok {
			result = append(result, b)
		}
	}
	return result
}

// EditServices reads the private map and returns the validated replacement
// for one host. The caller owns the map lock through atomic replacement.
// A nil body means that the operation made no change.
func EditServices(b Binding, enable bool) (name string, body []byte, err error) {
	data, err := ReadPrivate(bindingsName, maxBindings)
	if err != nil {
		return "", nil, err
	}
	file := struct {
		Version int         `json:"version"`
		Pairs   []pairEntry `json:"pairs"`
	}{Version: bindingFormat, Pairs: []pairEntry{}}
	if data != nil {
		if _, err := ParseBindings(data); err != nil {
			return "", nil, err
		}
		if err := json.Unmarshal(data, &file); err != nil {
			return "", nil, err
		}
	}
	pos := slices.IndexFunc(file.Pairs, func(p pairEntry) bool { return p.Host == b.Host })
	if pos < 0 {
		if !enable {
			return "", nil, nil
		}
		file.Pairs = append(file.Pairs, pairEntry{Host: b.Host, Peer: b.Peer, Root: b.Root, RootID: b.RootID, Pairing: b.Pairing, Scope: b.Scope})
		pos = len(file.Pairs) - 1
	}
	p := &file.Pairs[pos]
	if p.Root != b.Root || p.RootID != b.RootID {
		return "", nil, fmt.Errorf("link to %s belongs to a different root", b.Host)
	}
	if enable && (p.Peer != b.Peer || p.Pairing != b.Pairing || p.Scope != b.Scope) {
		return "", nil, fmt.Errorf("link to %s has a different key, pairing or scope; check both identities and explicitly unlink the old binding first", b.Host)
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
	data, err = json.MarshalIndent(file, "", "  ")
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
