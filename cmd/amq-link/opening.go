//go:build darwin || linux

package main

import (
	"encoding/binary"
	"io"

	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
)

// The negotiated protocol names only a service. This fixed opening selects
// a link inside the authenticated connection. No application data may flow
// until the far adapter has accepted the complete local binding.
const linkVersion = 1

func requestLink(s io.ReadWriter, id linkipc.LinkID) error {
	var request [4 + len(id)]byte
	request[0] = linkVersion
	binary.BigEndian.PutUint16(request[2:4], uint16(len(id)))
	copy(request[4:], id[:])
	if err := writeOpening(s, request[:]); err != nil {
		return err
	}
	var answer [1]byte
	if _, err := io.ReadFull(s, answer[:]); err != nil {
		return err
	}
	if answer[0] != 0 {
		return linkipc.Refusal(answer[0])
	}
	return nil
}

func readLink(s io.Reader) (linkipc.LinkID, error) {
	var id linkipc.LinkID
	var header [4]byte
	if err := readOpening(s, header[:]); err != nil {
		return id, err
	}
	if header[0] != linkVersion {
		return id, linkipc.RefusalVersion
	}
	if header[1] != 0 || int(binary.BigEndian.Uint16(header[2:])) != len(id) {
		return id, linkipc.RefusalMalformed
	}
	err := readOpening(s, id[:])
	return id, err
}

func readOpening(s io.Reader, data []byte) error {
	_, err := io.ReadFull(s, data)
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return linkipc.RefusalMalformed
	}
	return err
}

func writeOpening(w io.Writer, data []byte) error {
	n, err := w.Write(data)
	if err == nil && n != len(data) {
		return io.ErrShortWrite
	}
	return err
}
