package linkipc

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

// MinimumCompanionVersion is the first compatible companion release.
// Raise it for an incompatible IPC change or a new field in link.json or
// bindings.json. Older companions reject fields they do not recognize.
const MinimumCompanionVersion = "0.304.0"

const (
	version    = 1
	headerSize = 1 + 1 + 4
	maxData    = 64 << 10

	kindOpen    = 1
	kindOpened  = 2
	kindRefused = 3
	kindData    = 4
	kindFinish  = 5
	kindReset   = 6
)

// resetWait bounds the courtesy reset frame to a peer that does not read.
const resetWait = 100 * time.Millisecond

var (
	// ErrProtocol marks a peer that broke the frame format or order.
	ErrProtocol = errors.New("link protocol violation")
	// ErrReset reports that the peer abandoned the exchange.
	ErrReset = errors.New("link reset by peer")

	errVersion = fmt.Errorf("%w: unsupported version", ErrProtocol)
)

// Stream is one opened exchange. One reader and one writer may use it at the
// same time, and any method may be called while another one blocks. The first
// failure in either direction closes the connection and is returned by every
// later call. The caller must end the stream with Close or Reset.
type Stream struct {
	conn net.Conn

	readMu   sync.Mutex
	header   [headerSize]byte
	left     int // unread bytes of the current data frame
	received bool

	writeMu  sync.Mutex
	frame    []byte
	finished bool

	// mu guards the terminal state only. It is never held during I/O and no
	// other lock is taken under it.
	mu        sync.Mutex
	err       error
	stopWatch func() bool
}

func newStream(ctx context.Context, conn net.Conn) *Stream {
	s := &Stream{conn: conn}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopWatch = context.AfterFunc(ctx, func() { _ = s.fail(ctx.Err()) })
	return s
}

// Read returns the peer's bytes. It returns io.EOF only after the peer has
// finished its direction.
func (s *Stream) Read(p []byte) (int, error) {
	s.readMu.Lock()
	defer s.readMu.Unlock()
	if err := s.failure(); err != nil {
		return 0, err
	}
	if len(p) == 0 {
		return 0, nil
	}
	if s.received {
		return 0, io.EOF
	}
	if s.left == 0 {
		kind, size, err := s.readHeader()
		if err != nil {
			return 0, s.fail(err)
		}
		switch kind {
		case kindData:
			s.left = size
		case kindFinish:
			s.received = true
			return 0, io.EOF
		case kindReset:
			return 0, s.fail(ErrReset)
		default:
			return 0, s.fail(fmt.Errorf("%w: frame kind %d after opening", ErrProtocol, kind))
		}
	}
	n, err := s.conn.Read(p[:min(len(p), s.left)])
	s.left -= n
	if err != nil {
		err = s.fail(connError(err))
	}
	return n, err
}

// Write sends p in data frames of at most 64 KiB. After CloseWrite it fails
// without disturbing the reading direction.
func (s *Stream) Write(p []byte) (int, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.failure(); err != nil {
		return 0, err
	}
	if s.finished {
		return 0, errors.New("link write after CloseWrite")
	}
	written := 0
	for written < len(p) {
		n, err := s.writeFrame(kindData, p[written:min(len(p), written+maxData)])
		written += n
		if err != nil {
			return written, s.fail(err)
		}
	}
	return written, nil
}

// CloseWrite tells the peer that this direction is complete. It waits for a
// Write in progress, and the stream can still be read afterwards.
func (s *Stream) CloseWrite() error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.failure(); err != nil || s.finished {
		return err
	}
	if _, err := s.writeFrame(kindFinish, nil); err != nil {
		return s.fail(err)
	}
	s.finished = true
	return nil
}

// Close releases the stream at once and unblocks both directions. Call
// CloseWrite and read to io.EOF first. Otherwise the peer sees a failed exchange
// and can lose bytes that were already sent.
func (s *Stream) Close() error {
	_ = s.fail(net.ErrClosed)
	return nil
}

// Reset abandons the exchange. The peer's Read returns ErrReset when the stream
// has not failed, no Write is in progress and the peer reads promptly. Otherwise
// it sees the connection end early. After CloseWrite the peer's Read still ends
// with io.EOF, and only its writes fail.
func (s *Stream) Reset() {
	if s.writeMu.TryLock() {
		defer s.writeMu.Unlock()
		// A writer records its failure before it releases writeMu. A stream
		// that has not failed therefore holds no cut frame, and the peer reads
		// this header as a header.
		if s.failure() == nil && s.conn.SetWriteDeadline(time.Now().Add(resetWait)) == nil {
			_, _ = s.writeFrame(kindReset, nil)
		}
	}
	_ = s.fail(net.ErrClosed)
}

func (s *Stream) failure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// fail records the first terminal error, closes the connection to wake both
// directions and returns the recorded error. The cause is recorded before the
// close, so a woken call reports it instead of a closed connection.
func (s *Stream) fail(err error) error {
	s.mu.Lock()
	first := s.err == nil
	if first {
		s.err = err
	}
	err = s.err
	stop := s.stopWatch
	s.mu.Unlock()
	if first {
		stop()
		_ = s.conn.Close()
	}
	return err
}

// readHeader reads one frame header and checks its version, kind and length
// before any payload byte is read or allocated.
func (s *Stream) readHeader() (kind byte, size int, err error) {
	if err := s.readFull(s.header[:]); err != nil {
		return 0, 0, err
	}
	if s.header[0] != version {
		return 0, 0, errVersion
	}
	kind = s.header[1]
	var low, high uint32
	switch kind {
	case kindOpen:
		low, high = openFixed+1, openFixed+maxBinding
	case kindRefused:
		low, high = 1, 1
	case kindData:
		// An empty data frame would let a peer keep Read busy for nothing.
		low, high = 1, maxData
	case kindOpened, kindFinish, kindReset:
	default:
		return 0, 0, fmt.Errorf("%w: unknown frame kind %d", ErrProtocol, kind)
	}
	length := binary.BigEndian.Uint32(s.header[2:])
	if length < low || length > high {
		return 0, 0, fmt.Errorf("%w: frame kind %d has length %d", ErrProtocol, kind, length)
	}
	return kind, int(length), nil
}

// writeFrame sends one frame and returns how many payload bytes the connection
// took. The caller holds writeMu or has not shared the stream yet.
func (s *Stream) writeFrame(kind byte, payload []byte) (int, error) {
	s.frame = append(s.frame[:0], version, kind)
	s.frame = binary.BigEndian.AppendUint32(s.frame, uint32(len(payload)))
	s.frame = append(s.frame, payload...)
	sent := 0
	for sent < len(s.frame) {
		n, err := s.conn.Write(s.frame[sent:])
		sent += n
		if err == nil && n == 0 {
			err = io.ErrShortWrite
		}
		if err != nil {
			return max(0, sent-headerSize), connError(err)
		}
	}
	return len(payload), nil
}

// connError gives an error from conn one meaning for every connection type. A
// connection that ends early is io.ErrUnexpectedEOF, so a lost peer never looks
// like a finished one. A deadline is context.DeadlineExceeded.
func connError(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	if timeout, ok := errors.AsType[net.Error](err); ok && timeout.Timeout() {
		return context.DeadlineExceeded
	}
	return err
}
