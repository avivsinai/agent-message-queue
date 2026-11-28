package harness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
)

// Aliases are the user's declarations of compatible executable basenames.
type Aliases map[string]string

// ParseAliases reads the user harnesses.json document. Walk object members
// in input order so duplicate declarations cannot mask one another.
func ParseAliases(data []byte) (Aliases, error) {
	if !json.Valid(data) {
		return nil, fmt.Errorf("invalid JSON")
	}
	aliases := Aliases{}
	found := false
	err := objectMembers(data, func(key string, raw json.RawMessage) error {
		if key != "aliases" {
			return fmt.Errorf("unknown key %q", key)
		}
		if found {
			return fmt.Errorf("duplicate key %q", key)
		}
		found = true
		return objectMembers(raw, aliases.add)
	})
	if err != nil {
		return nil, err
	}
	return aliases, nil
}

// AliasKey gives the normalized lookup key for a basename the user can declare.
func AliasKey(base string) (string, error) {
	name := executableName(base)
	if filepath.Base(base) != base || name == "" || name == "." || name == ".." || strings.HasPrefix(name, "-") || strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789._+-") != "" {
		return "", fmt.Errorf("invalid alias basename %q", base)
	}
	if _, builtIn := executables[name]; builtIn || name == acpHost || name == Other || Lookup(name).Name != Other {
		return "", fmt.Errorf("alias %q is reserved", base)
	}
	return name, nil
}

func (aliases Aliases) add(base string, raw json.RawMessage) error {
	name, err := AliasKey(base)
	if err != nil {
		return err
	}
	if _, exists := aliases[name]; exists {
		return fmt.Errorf("duplicate alias %q after normalization", base)
	}
	var target string
	if err := json.Unmarshal(raw, &target); err != nil || Lookup(target).Name == Other {
		return fmt.Errorf("alias %q requires a known harness name, got %q", base, target)
	}
	aliases[name] = target
	return nil
}

// objectMembers receives syntactically valid JSON.
func objectMembers(raw []byte, visit func(string, json.RawMessage) error) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	token, _ := d.Token()
	if token != json.Delim('{') {
		return fmt.Errorf("expected an object")
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return err
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return err
		}
		if err := visit(key.(string), value); err != nil {
			return err
		}
	}
	return nil
}
