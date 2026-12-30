package usage

import (
	"encoding/binary"
	"encoding/gob"
	"errors"

	edge "github.com/avivsinai/agent-message-queue/usage/edge"
)

// historyStateFormat is the layout WriteState writes. It changes with the
// layout, with the row hash and with the filter's bit positions, so state of
// another meaning is never reused.
const historyStateFormat = 2

type historyStateHeader struct {
	Format             int
	Revision           uint64
	PriceHash          string
	ResponseFilterHash string
	Rows               int
	Probes             int
	Files              int
	Seen               []byte
	DupHashes          map[uint64][]string
}

type historyStateFile struct {
	Path        string
	Version     edge.HistoryRecordVersion
	Fingerprint string
	Missing     bool
	Sessions    []SessionRef
	Rows        int
	MaxLine     int64
	LastHash    uint64
	Digest      [32]byte
}

// WriteState writes what the next list-price merge needs to stay
// incremental. The merger must hold a committed merge.
func (m *HistoryMerger) WriteState(enc *gob.Encoder) error {
	if !m.committed || m.incremental == nil {
		return errors.New("history merger holds no committed merge")
	}
	state := m.incremental
	seen := make([]byte, 8*len(state.seen.words))
	for i, word := range state.seen.words {
		binary.LittleEndian.PutUint64(seen[8*i:], word)
	}
	if err := enc.Encode(historyStateHeader{Format: historyStateFormat, Revision: state.revision, PriceHash: state.priceHash,
		ResponseFilterHash: m.responseFilterHash, Rows: state.rows, Probes: state.seen.probes, Files: len(state.files), Seen: seen, DupHashes: state.dupHashes}); err != nil {
		return err
	}
	for path, file := range state.files {
		if err := enc.Encode(historyStateFile{Path: path, Version: file.version, Fingerprint: file.fingerprint, Missing: file.missing,
			Sessions: file.sessions, Rows: file.rows, MaxLine: file.maxLine, LastHash: file.lastHash, Digest: file.digest}); err != nil {
			return err
		}
	}
	return nil
}

// RestoreHistoryMerger returns a merger in the state WriteState wrote. The
// caller verifies the bytes first; state of another format is an error, and
// the caller then merges in full.
func RestoreHistoryMerger(store edge.HistoryPersistence, dec *gob.Decoder) (*HistoryMerger, error) {
	var header historyStateHeader
	if err := dec.Decode(&header); err != nil {
		return nil, err
	}
	words := len(header.Seen) / 8
	if header.Format != historyStateFormat || header.Probes < 1 || header.Files < 0 ||
		words == 0 || len(header.Seen)%8 != 0 || words&(words-1) != 0 || words*64 > historyMaxRetainedBloomBits {
		return nil, errors.New("history merge state has another format")
	}
	seen := newHistoryBloom(uint64(words)*64, header.Probes)
	for i := range seen.words {
		seen.words[i] = binary.LittleEndian.Uint64(header.Seen[8*i:])
	}
	state := &historyRetained{revision: header.Revision, priceHash: header.PriceHash, rows: header.Rows,
		files: map[string]historyRetainedFile{}, seen: seen, dupHashes: header.DupHashes}
	if state.dupHashes == nil {
		state.dupHashes = map[uint64][]string{}
	}
	for range header.Files {
		var file historyStateFile
		if err := dec.Decode(&file); err != nil {
			return nil, err
		}
		state.files[file.Path] = historyRetainedFile{version: file.Version, versionCaptured: true, fingerprint: file.Fingerprint,
			missing: file.Missing, sessions: file.Sessions, rows: file.Rows, maxLine: file.MaxLine, lastHash: file.LastHash, digest: file.Digest}
	}
	return &HistoryMerger{store: store, incremental: state, committed: true, responseFilterHash: header.ResponseFilterHash}, nil
}
