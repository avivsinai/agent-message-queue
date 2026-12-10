package format

import (
	"encoding/json"
	"errors"
	"fmt"
)

// JSONKeyPolicy applies one decoder contract while WalkJSONKeys owns token
// traversal. Path is the root used in errors. Empty Path skips path building.
type JSONKeyPolicy struct {
	Path           string
	Fold           bool
	ObjectOnly     bool
	ValidateKey    func(string) error
	DuplicateKey   func(path, key string) error
	EnterContainer func(path string, depth int) error
}

// WalkJSONKeys walks one complete JSON value and rejects duplicate object keys.
// The caller owns trailing-value handling and decoder options such as UseNumber.
func WalkJSONKeys(decoder *json.Decoder, policy JSONKeyPolicy) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if policy.ObjectOnly {
		delimiter, ok := token.(json.Delim)
		if !ok || delimiter != '{' {
			return errors.New("want a JSON object")
		}
	}
	return walkJSONKeyToken(decoder, token, policy.Path, 0, policy)
}

func walkJSONKeyValue(decoder *json.Decoder, path string, depth int, policy JSONKeyPolicy) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	return walkJSONKeyToken(decoder, token, path, depth, policy)
}

func walkJSONKeyToken(decoder *json.Decoder, token json.Token, path string, depth int, policy JSONKeyPolicy) error {
	delimiter, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	if policy.EnterContainer != nil {
		if err := policy.EnterContainer(path, depth); err != nil {
			return err
		}
	}
	switch delimiter {
	case '{':
		seen := make(map[string]struct{})
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return fmt.Errorf("JSON object key at %s is not a string", path)
			}
			identity := key
			if policy.Fold {
				identity = FoldJSONKey(key)
			}
			if _, duplicate := seen[identity]; duplicate {
				if policy.DuplicateKey != nil {
					return policy.DuplicateKey(path, key)
				}
				return fmt.Errorf("duplicate key %q", pathJoin(path, key))
			}
			seen[identity] = struct{}{}
			if policy.ValidateKey != nil {
				if err := policy.ValidateKey(key); err != nil {
					return err
				}
			}
			childPath := path
			if path != "" {
				childPath = pathJoin(path, key)
			}
			if err := walkJSONKeyValue(decoder, childPath, depth+1, policy); err != nil {
				return err
			}
		}
	case '[':
		for index := 0; decoder.More(); index++ {
			elementPath := path
			if path != "" {
				elementPath = fmt.Sprintf("%s[%d]", path, index)
			}
			if err := walkJSONKeyValue(decoder, elementPath, depth+1, policy); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unexpected JSON delimiter %q at %s", delimiter, path)
	}
	_, err := decoder.Token()
	return err
}
