//go:build darwin || linux

package cli

import "strings"

// osc7501MaxBody bounds one buffered OSC 7501 body. A longer sequence passes
// through unchanged and changes no state.
const osc7501MaxBody = 64 << 10

// osc7501Prefix starts the body of a program status sequence, such as
// ESC ] 7501 ; state=<idle|working|done|blocked>[:kind=<k>][:id=..][:msg=..]
// terminated by BEL or ESC \ (agy with AGY_CLI_OSC7501=on, or Grok).
const osc7501Prefix = "7501;"

type osc7501State uint8

const (
	osc7501Text osc7501State = iota
	osc7501Esc
	osc7501Body
	osc7501BodyEsc
	osc7501String
	osc7501StringEsc
)

// osc7501Parser scans a terminal output stream for OSC 7501 status
// sequences. It passes every other byte through unchanged, keeps a sequence
// split across writes, and passes each status sequence on once it is read
// whole. Other OSC sequences pass through as soon as their body stops
// matching the prefix, so they are never held back. A DCS, SOS, PM or APC
// string, such as tmux's passthrough wrapper, passes through unread up to
// its ESC \: a status or query inside it is the outer terminal's.
type osc7501Parser struct {
	// onState gets each status record; id is "" for the program's own
	// record and names a child's, such as a subagent's.
	onState func(state, kind, id string)
	// onQuery, when set, answers the status query (7501;?) as the
	// program's terminal. It gets the query's terminator, BEL or ESC \, and
	// the query is not passed on.
	onQuery func(terminator string)
	state   osc7501State
	pending []byte // ESC ] and the body bytes seen so far
}

// feed returns the bytes to show for p.
func (p *osc7501Parser) feed(in []byte) []byte {
	out := make([]byte, 0, len(in))
	for _, b := range in {
		out = p.step(out, b)
	}
	return out
}

// step reads one byte and returns out with the bytes to show added.
func (p *osc7501Parser) step(out []byte, b byte) []byte {
	switch p.state {
	case osc7501Text:
		if b == 0x1b {
			p.state = osc7501Esc
			p.pending = append(p.pending[:0], b)
			return out
		}
		out = append(out, b)
	case osc7501Esc:
		if b == ']' {
			p.state = osc7501Body
			p.pending = append(p.pending, b)
			return out
		}
		out = p.flush(out)
		switch b {
		case 0x1b:
			p.state = osc7501Esc
			p.pending = append(p.pending[:0], b)
			return out
		case 'P', 'X', '^', '_':
			p.state = osc7501String
		}
		out = append(out, b)
	case osc7501String:
		out = append(out, b)
		switch b {
		case 0x1b:
			p.state = osc7501StringEsc
		case 0x18, 0x1a:
			// CAN and SUB cancel the string, as they do in a terminal.
			p.state = osc7501Text
		}
	case osc7501StringEsc:
		// ESC \ ends the string. tmux doubles each ESC inside its
		// wrapper, so ESC ESC is one escaped ESC and does not end it.
		out = append(out, b)
		p.state = osc7501String
		if b == '\\' || b == 0x18 || b == 0x1a {
			p.state = osc7501Text
		}
	case osc7501Body:
		body := len(p.pending) - 2
		switch {
		case b == 0x18 || b == 0x1a:
			// CAN and SUB cancel the sequence, as they do in a terminal: it
			// passes through unread, and the text after it shows.
			p.pending = append(p.pending, b)
			out = p.flush(out)
		case b == 0x07:
			out = p.finish(out, b)
		case b == 0x1b:
			p.state = osc7501BodyEsc
			p.pending = append(p.pending, b)
		case body < len(osc7501Prefix) && b != osc7501Prefix[body], body >= osc7501MaxBody:
			p.pending = append(p.pending, b)
			out = p.flush(out)
		default:
			p.pending = append(p.pending, b)
		}
	case osc7501BodyEsc:
		if b == '\\' {
			p.pending = append(p.pending, b)
			return p.finish(out, 0)
		}
		// Another byte after ESC leaves the sequence unfinished: it passes
		// through, and that ESC starts the next sequence, such as a string.
		// A CAN or SUB there ends it as well.
		p.pending = p.pending[:len(p.pending)-1]
		out = p.flush(out)
		p.state, p.pending = osc7501Esc, append(p.pending, 0x1b)
		return p.step(out, b)
	}
	return out
}

// end returns the bytes still held when the output ends, such as an
// unfinished sequence, so they are shown.
func (p *osc7501Parser) end() []byte {
	return p.flush(nil)
}

// flush passes the held bytes through unchanged.
func (p *osc7501Parser) flush(out []byte) []byte {
	out = append(out, p.pending...)
	p.pending = p.pending[:0]
	p.state = osc7501Text
	return out
}

// finish handles one complete sequence; bel is its BEL terminator, or 0 for
// an ESC \ already in pending.
func (p *osc7501Parser) finish(out []byte, bel byte) []byte {
	if bel != 0 {
		p.pending = append(p.pending, bel)
	}
	end := len(p.pending) - 1
	if bel == 0 {
		end--
	}
	body := string(p.pending[2:end])
	rest, ok := strings.CutPrefix(body, osc7501Prefix)
	if !ok {
		return p.flush(out)
	}
	if strings.TrimSpace(rest) == "?" && p.onQuery != nil {
		p.onQuery(string(p.pending[end:]))
		p.pending, p.state = p.pending[:0], osc7501Text
		return out
	}
	// The fields are key=value pairs in any order.
	var state, kind, id string
	for field := range strings.SplitSeq(rest, ":") {
		key, value, _ := strings.Cut(field, "=")
		switch key {
		case "state":
			state = value
		case "kind":
			kind = value
		case "id":
			id = value
		}
	}
	if state != "" && p.onState != nil {
		p.onState(state, kind, id)
	}
	return p.flush(out)
}
