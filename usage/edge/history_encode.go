package edge

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
)

// WriteHistoryIndex keeps admission and persistence byte-identical without
// asking encoding/json to buffer the whole file map on either pass.
func WriteHistoryIndex(w io.Writer, index HistoryIndex) error {
	files := index.Files
	if len(files) == 0 {
		return json.NewEncoder(w).Encode(index)
	}
	index.Files = nil
	header, err := json.Marshal(index)
	if err != nil {
		return err
	}
	before, after, ok := bytes.Cut(header, []byte(`"files":null`))
	if !ok {
		return errors.New("history index: missing files field")
	}
	var buf bytes.Buffer
	buf.Write(before)
	buf.WriteString(`"files":{`)
	enc := json.NewEncoder(&buf)
	for i, path := range slices.Sorted(maps.Keys(files)) {
		if i > 0 {
			buf.WriteByte(',')
		}
		if err := enc.Encode(path); err != nil {
			return err
		}
		// Replace the encoder's newline after the key and omit it after the value.
		buf.Bytes()[buf.Len()-1] = ':'
		if err := enc.Encode(files[path]); err != nil {
			return err
		}
		buf.Truncate(buf.Len() - 1)
		if _, err := buf.WriteTo(w); err != nil {
			return err
		}
	}
	buf.WriteByte('}')
	buf.Write(after)
	buf.WriteByte('\n')
	_, err = buf.WriteTo(w)
	return err
}
