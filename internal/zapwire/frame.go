// Package zapwire exchanges zap transaction frames over a pinned bridge
// Noise session. It does not authorize a transaction or write its journal.
package zapwire

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

const (
	Protocol       = 1
	MaxChunkBytes  = 1 << 20
	maxHeaderBytes = 64 << 10
)

const (
	frameProbe byte = 20 + iota
	frameProbeOK
	frameHello
	frameHelloOK
	frameOffer
	frameOfferOK
	frameChunk
	framePrepared
	frameGrant
	frameActivated
	frameAck
	frameAbort
	frameRefuse
	framePull
	frameProbeTransfers
)

// Refusal is a peer's typed protocol refusal. Transport failures are not
// converted into protocol refusals.
type Refusal struct {
	Code string `json:"code"`
	Line string `json:"line"`
}

func (e *Refusal) Error() string { return e.Code + ": " + e.Line }

type chunkHeader struct {
	Name   string `json:"name"`
	Offset int64  `json:"offset"`
}

// Conn carries one transaction. Callers serialize requests; the server reads
// and answers one frame at a time.
type Conn struct {
	session     *xferv3.Session
	offer       zaptx.Offer
	artifact    int
	artifactOff int64
	granted     zaptx.Grant
}

func NewConn(session *xferv3.Session) *Conn { return &Conn{session: session} }

func encodeFrame(kind byte, value any) ([]byte, error) {
	header, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode zap frame: %w", err)
	}
	if len(header) == 0 || len(header) > maxHeaderBytes {
		return nil, errors.New("PROTO_MISMATCH: invalid zap header length")
	}
	return append([]byte{kind}, header...), nil
}

func decodeJSON(body []byte, value any) error {
	if len(body) == 0 || len(body) > maxHeaderBytes || !utf8.Valid(body) || format.RejectDuplicateJSONKeysFold(body, "") != nil {
		return errors.New("PROTO_MISMATCH: invalid zap JSON header")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(value); err != nil {
		return fmt.Errorf("PROTO_MISMATCH: invalid zap header: %w", err)
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		return errors.New("PROTO_MISMATCH: trailing zap JSON")
	}
	return nil
}

func (c *Conn) send(kind byte, value any) error {
	frame, err := encodeFrame(kind, value)
	if err != nil {
		return err
	}
	return c.session.Send(frame[0], frame[1:])
}

func (c *Conn) recv() (byte, []byte, error) {
	kind, body, err := c.session.Recv()
	if err != nil {
		return 0, nil, err
	}
	if len(body) > maxHeaderBytes && kind != frameChunk {
		return 0, nil, errors.New("PROTO_MISMATCH: zap frame header exceeds 64 KiB")
	}
	return kind, body, nil
}

func (c *Conn) request(kind byte, value any, expected byte) ([]byte, error) {
	if err := c.send(kind, value); err != nil {
		return nil, err
	}
	got, body, err := c.recv()
	if err != nil {
		return nil, err
	}
	if got == frameRefuse {
		var refusal Refusal
		if err := decodeJSON(body, &refusal); err != nil {
			return nil, err
		}
		if refusal.Code == "" || refusal.Line == "" {
			return nil, errors.New("PROTO_MISMATCH: incomplete refusal")
		}
		return nil, &refusal
	}
	if got != expected {
		return nil, fmt.Errorf("PROTO_MISMATCH: expected zap frame %d, received %d", expected, got)
	}
	return body, nil
}

const probeTransferPageLimit = 100

func validateTransferPage(page *zaptx.ProbeTransfers, count int, after string) error {
	if page == nil || page.Count != count || count < 0 || len(page.Transfers) > probeTransferPageLimit {
		return errors.New("PROTO_MISMATCH: invalid pending transfer page")
	}
	if len(page.Transfers) == 0 {
		if count == 0 && !page.More {
			return nil
		}
		return errors.New("PROTO_MISMATCH: empty pending transfer page")
	}
	previous := after
	for _, transfer := range page.Transfers {
		if _, err := xferv3.ParseID(transfer.ID); err != nil || transfer.ID <= previous || transfer.Age < 0 {
			return errors.New("PROTO_MISMATCH: invalid pending transfer evidence")
		}
		previous = transfer.ID
	}
	if page.More && len(page.Transfers) != probeTransferPageLimit {
		return errors.New("PROTO_MISMATCH: partial pending transfer page")
	}
	return nil
}

func (c *Conn) Probe(_ context.Context, probe zaptx.Probe) (zaptx.ProbeOK, error) {
	var answer zaptx.ProbeOK
	body, err := c.request(frameProbe, probe, frameProbeOK)
	if err != nil {
		return answer, err
	}
	err = decodeJSON(body, &answer)
	return answer, err
}

func (c *Conn) PendingTransfers(_ context.Context) (*zaptx.ProbeTransfers, error) {
	var answer *zaptx.ProbeTransfers
	after := ""
	var transfers []zaptx.ProbeTransfer
	count := -1
	for {
		body, err := c.request(frameProbeTransfers, zaptx.ProbeTransferPage{After: after}, frameProbeOK)
		if err != nil {
			return nil, err
		}
		page := new(zaptx.ProbeTransfers)
		if err := decodeJSON(body, page); err != nil {
			return nil, err
		}
		if count < 0 {
			count = page.Count
		}
		if err := validateTransferPage(page, count, after); err != nil {
			return nil, err
		}
		if len(transfers)+len(page.Transfers) > count || page.More && len(transfers)+len(page.Transfers) >= count {
			return nil, errors.New("PROTO_MISMATCH: invalid pending transfer count")
		}
		transfers = append(transfers, page.Transfers...)
		if !page.More {
			break
		}
		after = page.Transfers[len(page.Transfers)-1].ID
	}
	if len(transfers) != count {
		return nil, errors.New("PROTO_MISMATCH: pending transfer count does not match pages")
	}
	answer = &zaptx.ProbeTransfers{Count: count, Transfers: transfers}
	return answer, nil
}

func (c *Conn) Hello(_ context.Context, hello zaptx.Hello) (zaptx.HelloOK, error) {
	var answer zaptx.HelloOK
	body, err := c.request(frameHello, hello, frameHelloOK)
	if err != nil {
		return answer, err
	}
	return answer, decodeJSON(body, &answer)
}

func (c *Conn) Offer(_ context.Context, offer zaptx.Offer, reader io.Reader) error {
	for _, artifact := range offer.Artifacts {
		if artifact.Name == "" || artifact.Size < 0 {
			return errors.New("invalid zap artifact descriptor")
		}
	}
	body, err := c.request(frameOffer, offer, frameOfferOK)
	if err != nil {
		return err
	}
	var accepted struct {
		Tx string `json:"tx"`
	}
	if err := decodeJSON(body, &accepted); err != nil || accepted.Tx != offer.Tx {
		return errors.New("PROTO_MISMATCH: offer acknowledgement does not match transaction")
	}
	for _, artifact := range offer.Artifacts {
		for offset := int64(0); offset < artifact.Size; {
			size := min(int64(MaxChunkBytes), artifact.Size-offset)
			header, err := json.Marshal(chunkHeader{Name: artifact.Name, Offset: offset})
			if err != nil {
				return err
			}
			body := make([]byte, 4+len(header)+int(size))
			binary.BigEndian.PutUint32(body, uint32(len(header)))
			copy(body[4:], header)
			if _, err := io.ReadFull(reader, body[4+len(header):]); err != nil {
				return fmt.Errorf("read zap artifact %s: %w", artifact.Name, err)
			}
			if err := c.session.Send(frameChunk, body); err != nil {
				return err
			}
			offset += size
		}
	}
	var extra [1]byte
	if n, err := reader.Read(extra[:]); n != 0 || err == nil {
		return errors.New("zap artifact stream exceeds declared size")
	} else if !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func (c *Conn) Prepared(_ context.Context) (zaptx.Prepared, error) {
	var answer zaptx.Prepared
	body, err := c.request(framePrepared, struct{}{}, framePrepared)
	if err != nil {
		return answer, err
	}
	return answer, decodeJSON(body, &answer)
}

func (c *Conn) Grant(_ context.Context, grant zaptx.Grant) error {
	body, err := c.request(frameGrant, grant, frameAck)
	if err != nil {
		return err
	}
	if err := decodeJSON(body, &struct{}{}); err != nil {
		return err
	}
	c.granted = grant
	return nil
}

func (c *Conn) Activated(_ context.Context) (zaptx.Activated, error) {
	if c.granted.Tx == "" {
		return zaptx.Activated{}, errors.New("grant required")
	}
	activated := zaptx.Activated{Tx: c.granted.Tx, Epoch: c.granted.Epoch}
	var answer zaptx.Activated
	body, err := c.request(frameActivated, activated, frameActivated)
	if err != nil {
		return answer, err
	}
	return answer, decodeJSON(body, &answer)
}

func (c *Conn) Ack(_ context.Context, tx string) error {
	body, err := c.request(frameAck, struct {
		Tx string `json:"tx"`
	}{tx}, frameAck)
	if err != nil {
		return err
	}
	return decodeJSON(body, &struct{}{})
}

func (c *Conn) Abort(_ context.Context, tx string) error {
	body, err := c.request(frameAbort, struct {
		Tx string `json:"tx"`
	}{tx}, frameAck)
	if err != nil {
		return err
	}
	return decodeJSON(body, &struct{}{})
}

// ReadRequest reads a request header. The caller must consume an offered
// artifact stream with NextChunk before reading the next request.
func (c *Conn) ReadRequest() (byte, []byte, error) {
	kind, body, err := c.recv()
	if err != nil {
		return 0, nil, err
	}
	if kind == frameOffer {
		if c.artifact < len(c.offer.Artifacts) {
			return 0, nil, errors.New("PROTO_MISMATCH: unconsumed zap artifacts")
		}
		var offer zaptx.Offer
		if err := decodeJSON(body, &offer); err != nil {
			return 0, nil, err
		}
		if err := zaptx.ValidateArtifacts(offer.Artifacts); err != nil {
			return 0, nil, err
		}
		c.offer = offer
		c.artifact, c.artifactOff = 0, 0
	}
	return kind, body, nil
}

// NextChunk validates an artifact's descriptor order, offset and byte count.
func (c *Conn) NextChunk() (chunkHeader, []byte, error) {
	c.skipEmptyArtifacts()
	if c.artifact >= len(c.offer.Artifacts) {
		return chunkHeader{}, nil, errors.New("PROTO_MISMATCH: unexpected zap chunk")
	}
	kind, body, err := c.recv()
	if err != nil {
		return chunkHeader{}, nil, err
	}
	if kind != frameChunk || len(body) < 4 {
		return chunkHeader{}, nil, errors.New("PROTO_MISMATCH: expected zap chunk")
	}
	length := int(binary.BigEndian.Uint32(body))
	if length == 0 || length > maxHeaderBytes || len(body) < 4+length {
		return chunkHeader{}, nil, errors.New("PROTO_MISMATCH: invalid zap chunk header")
	}
	var header chunkHeader
	if err := decodeJSON(body[4:4+length], &header); err != nil {
		return chunkHeader{}, nil, err
	}
	data := body[4+length:]
	artifact := c.offer.Artifacts[c.artifact]
	if header.Name != artifact.Name || header.Offset != c.artifactOff || len(data) == 0 || len(data) > MaxChunkBytes || int64(len(data)) > artifact.Size-c.artifactOff {
		return chunkHeader{}, nil, errors.New("PROTO_MISMATCH: zap chunk does not match the offer")
	}
	c.artifactOff += int64(len(data))
	if c.artifactOff == artifact.Size {
		c.artifact++
		c.artifactOff = 0
	}
	return header, data, nil
}

// DiscardOffer consumes the declared artifacts after a receiver-side failure.
// The peer may finish sending before it reads the terminal refusal (A16).
func (c *Conn) DiscardOffer() error {
	c.skipEmptyArtifacts()
	for c.artifact < len(c.offer.Artifacts) {
		if _, _, err := c.NextChunk(); err != nil {
			return err
		}
	}
	return nil
}

func (c *Conn) skipEmptyArtifacts() {
	for c.artifact < len(c.offer.Artifacts) && c.offer.Artifacts[c.artifact].Size == 0 {
		c.artifact++
	}
}

func (c *Conn) Reply(kind byte, value any) error { return c.send(kind, value) }

func (c *Conn) Refuse(code, line string) error {
	return c.send(frameRefuse, Refusal{Code: code, Line: line})
}

// Pull asks the pinned peer to reverse roles on this authenticated session:
// the dialing side becomes the destination and the server becomes the source.
// A successful answer is the source Hello; the caller then runs the ordinary
// destination exchange. A refusal keeps the local role unchanged.
func (c *Conn) Pull(_ context.Context, pull zaptx.Pull) (zaptx.Hello, error) {
	var hello zaptx.Hello
	body, err := c.request(framePull, pull, frameHello)
	if err != nil {
		return hello, err
	}
	if err := decodeJSON(body, &hello); err != nil {
		return hello, err
	}
	if hello.Proto != Protocol {
		return hello, errors.New("PROTO_MISMATCH: expected zap protocol 1")
	}
	return hello, nil
}
