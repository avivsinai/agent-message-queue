// Package jsonkeys walks JSON object keys without depending on a queue or wire contract.
package jsonkeys

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// JSONKeyPath is a lazy JSON path. String renders it; walkers do not render it
// while scanning valid input.
type JSONKeyPath struct {
	root   string
	parent *JSONKeyPath
	key    string
	index  int
	array  bool
}

// String renders a path such as $.items[2].name.
func (p *JSONKeyPath) String() string {
	if p == nil {
		return ""
	}
	var segments []*JSONKeyPath
	for current := p; current != nil; current = current.parent {
		segments = append(segments, current)
	}
	var builder strings.Builder
	for i := len(segments) - 1; i >= 0; i-- {
		segment := segments[i]
		builder.WriteString(segment.root)
		switch {
		case segment.array:
			fmt.Fprintf(&builder, "[%d]", segment.index)
		case segment.key != "":
			if segment.parent != nil {
				builder.WriteByte('.')
			}
			builder.WriteString(segment.key)
		}
	}
	return builder.String()
}

func childPath(parent *JSONKeyPath, key string, index int, array bool) *JSONKeyPath {
	if parent == nil {
		return nil
	}
	return &JSONKeyPath{parent: parent, key: key, index: index, array: array}
}

// JSONKeyPolicy applies one decoder contract while WalkJSONKeys owns token
// traversal. Path is the root used in errors. Empty Path skips path building.
type JSONKeyPolicy struct {
	Path           string
	FoldKey        func(string) string
	ObjectOnly     bool
	ValidateKey    func(string) error
	DuplicateKey   func(path *JSONKeyPath, key string) error
	EnterContainer func(path *JSONKeyPath, depth int) error
}

type jsonKeyFrame struct {
	object    bool
	expectKey bool
	seen      map[string]struct{}
	path      *JSONKeyPath
	valuePath *JSONKeyPath
	index     int
}

// WalkJSONKeys walks one complete JSON value and rejects duplicate object keys.
// The caller owns trailing-value handling and decoder options such as UseNumber.
func WalkJSONKeys(decoder *json.Decoder, policy JSONKeyPolicy) error {
	var root *JSONKeyPath
	if policy.Path != "" {
		root = &JSONKeyPath{root: policy.Path}
	}
	var stack []*jsonKeyFrame
	for {
		path := root
		if len(stack) > 0 {
			top := stack[len(stack)-1]
			if !top.object || top.expectKey {
				if !decoder.More() {
					if len(stack) == 1 && policy.ObjectOnly {
						return nil // The context decoder leaves the root close to json.Unmarshal.
					}
					if _, err := decoder.Token(); err != nil {
						return err
					}
					stack = stack[:len(stack)-1]
					if len(stack) == 0 {
						return nil
					}
					if stack[len(stack)-1].object {
						stack[len(stack)-1].expectKey = true
					}
					continue
				}
			}
			if top.object && top.expectKey {
				token, err := decoder.Token()
				if err != nil {
					return err
				}
				key, ok := token.(string)
				if !ok {
					return fmt.Errorf("JSON object key at %s is not a string", top.path.String())
				}
				identity := key
				if policy.FoldKey != nil {
					identity = policy.FoldKey(key)
				}
				if _, duplicate := top.seen[identity]; duplicate {
					if policy.DuplicateKey != nil {
						return policy.DuplicateKey(top.path, key)
					}
					path := key
					if top.path != nil {
						path = childPath(top.path, key, 0, false).String()
					}
					return fmt.Errorf("duplicate key %q", path)
				}
				top.seen[identity] = struct{}{}
				if policy.ValidateKey != nil {
					if err := policy.ValidateKey(key); err != nil {
						return err
					}
				}
				top.expectKey = false
				top.valuePath = childPath(top.path, key, 0, false)
				continue
			}
			path = top.valuePath
			if !top.object {
				top.valuePath = childPath(top.path, "", top.index, true)
				top.index++
				path = top.valuePath
			}
		}
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		delimiter, container := token.(json.Delim)
		if len(stack) == 0 && policy.ObjectOnly && (!container || delimiter != '{') {
			return errors.New("want a JSON object")
		}
		if !container {
			if len(stack) == 0 {
				return nil
			}
			if stack[len(stack)-1].object {
				stack[len(stack)-1].expectKey = true
			}
			continue
		}
		switch delimiter {
		case '{', '[':
			if policy.EnterContainer != nil {
				if err := policy.EnterContainer(path, len(stack)); err != nil {
					return err
				}
			}
			stack = append(stack, &jsonKeyFrame{object: delimiter == '{', expectKey: delimiter == '{', seen: map[string]struct{}{}, path: path})
		default:
			return fmt.Errorf("unexpected JSON delimiter %q at %s", delimiter, path.String())
		}
	}
}
