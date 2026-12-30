package linkipc

import (
	"bufio"
	"errors"
	"io"
	"time"
)

// PairOpen is private to one foreground bridge and its transport helper.
// The issuer supplies only the public half of the disposable transport.
// A joining helper uses the seed only for the outer connection. Both sides
// authenticate the inner connection with their own permanent transport key.
type PairOpen struct {
	Relay       RelayRoute
	Local       string
	Expires     int64
	GuestPublic []byte `json:",omitempty"`
	GuestSeed   []byte `json:",omitempty"`
	Issuer      string `json:",omitempty"`
}

const (
	PairLifetime   = 5 * time.Minute
	PairFrameLimit = 8 << 10
	PairReady      = "ready"
)

// PairLine reads one bounded frame. The helper forwards the two application
// frames unchanged and never interprets an offer, a recipient or a queue.
func PairLine(r *bufio.Reader) ([]byte, error) {
	line, err := r.ReadSlice('\n')
	if err != nil || len(line) < 2 || len(line) > PairFrameLimit {
		return nil, errors.New("incomplete pairing exchange")
	}
	return line[:len(line)-1], nil
}

func WritePairLine(w io.Writer, body []byte) error {
	if len(body) == 0 || len(body) >= PairFrameLimit {
		return errors.New("invalid pairing frame length")
	}
	// The caller lends the frame buffer for this write, including any spare
	// capacity. PairLine already has the newline in one spare byte.
	n, err := w.Write(append(body, '\n'))
	if err == nil && n != len(body)+1 {
		return io.ErrShortWrite
	}
	return err
}
