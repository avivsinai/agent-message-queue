package claude

import (
	"encoding/json"
	"fmt"
)

// jsonSpan is a validated JSON value and its exact byte offsets. The settings
// editor uses offsets instead of reformatting unrelated owner configuration.
type jsonSpan struct {
	kind     byte
	start    int
	end      int
	text     string
	fields   map[string]jsonField
	ordered  []jsonField
	elements []jsonSpan
}

type jsonField struct {
	name     string
	keyStart int
	value    jsonSpan
}

type jsonSpanParser struct {
	data []byte
	pos  int
}

func parseJSONSpans(data []byte) (jsonSpan, error) {
	p := jsonSpanParser{data: data}
	node, err := p.value()
	if err != nil {
		return jsonSpan{}, err
	}
	p.space()
	if p.pos != len(data) || node.kind != '{' {
		return jsonSpan{}, fmt.Errorf("settings root must be one JSON object")
	}
	return node, nil
}

func (p *jsonSpanParser) space() {
	for p.pos < len(p.data) {
		switch p.data[p.pos] {
		case ' ', '\t', '\r', '\n':
			p.pos++
		default:
			return
		}
	}
}

func (p *jsonSpanParser) value() (jsonSpan, error) {
	p.space()
	if p.pos >= len(p.data) {
		return jsonSpan{}, fmt.Errorf("missing JSON value")
	}
	start := p.pos
	switch p.data[p.pos] {
	case '{':
		return p.object(start)
	case '[':
		return p.array(start)
	case '"':
		text, err := p.string()
		if err != nil {
			return jsonSpan{}, err
		}
		return jsonSpan{kind: '"', start: start, end: p.pos, text: text}, nil
	default:
		for p.pos < len(p.data) {
			switch p.data[p.pos] {
			case ',', '}', ']', ' ', '\t', '\r', '\n':
				return jsonSpan{kind: p.data[start], start: start, end: p.pos, text: string(p.data[start:p.pos])}, nil
			default:
				p.pos++
			}
		}
		return jsonSpan{kind: p.data[start], start: start, end: p.pos, text: string(p.data[start:p.pos])}, nil
	}
}

func (p *jsonSpanParser) string() (string, error) {
	start := p.pos
	p.pos++
	for p.pos < len(p.data) {
		if p.data[p.pos] == '\\' {
			p.pos += 2
			continue
		}
		if p.data[p.pos] == '"' {
			p.pos++
			var text string
			if err := json.Unmarshal(p.data[start:p.pos], &text); err != nil {
				return "", fmt.Errorf("invalid JSON string: %w", err)
			}
			return text, nil
		}
		p.pos++
	}
	return "", fmt.Errorf("unterminated JSON string")
}

func (p *jsonSpanParser) object(start int) (jsonSpan, error) {
	node := jsonSpan{kind: '{', start: start, fields: map[string]jsonField{}}
	p.pos++
	p.space()
	if p.pos < len(p.data) && p.data[p.pos] == '}' {
		p.pos++
		node.end = p.pos
		return node, nil
	}
	for {
		p.space()
		keyStart := p.pos
		if p.pos >= len(p.data) || p.data[p.pos] != '"' {
			return jsonSpan{}, fmt.Errorf("object key is not a string")
		}
		name, err := p.string()
		if err != nil {
			return jsonSpan{}, err
		}
		p.space()
		if p.pos >= len(p.data) || p.data[p.pos] != ':' {
			return jsonSpan{}, fmt.Errorf("object key has no value")
		}
		p.pos++
		value, err := p.value()
		if err != nil {
			return jsonSpan{}, err
		}
		if _, exists := node.fields[name]; exists {
			return jsonSpan{}, fmt.Errorf("duplicate JSON key %q", name)
		}
		field := jsonField{name: name, keyStart: keyStart, value: value}
		node.fields[name] = field
		node.ordered = append(node.ordered, field)
		p.space()
		if p.pos >= len(p.data) {
			return jsonSpan{}, fmt.Errorf("unterminated JSON object")
		}
		if p.data[p.pos] == '}' {
			p.pos++
			node.end = p.pos
			return node, nil
		}
		if p.data[p.pos] != ',' {
			return jsonSpan{}, fmt.Errorf("invalid object separator")
		}
		p.pos++
	}
}

func (p *jsonSpanParser) array(start int) (jsonSpan, error) {
	node := jsonSpan{kind: '[', start: start}
	p.pos++
	p.space()
	if p.pos < len(p.data) && p.data[p.pos] == ']' {
		p.pos++
		node.end = p.pos
		return node, nil
	}
	for {
		value, err := p.value()
		if err != nil {
			return jsonSpan{}, err
		}
		node.elements = append(node.elements, value)
		p.space()
		if p.pos >= len(p.data) {
			return jsonSpan{}, fmt.Errorf("unterminated JSON array")
		}
		if p.data[p.pos] == ']' {
			p.pos++
			node.end = p.pos
			return node, nil
		}
		if p.data[p.pos] != ',' {
			return jsonSpan{}, fmt.Errorf("invalid array separator")
		}
		p.pos++
	}
}
