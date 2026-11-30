package board

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// RequestQuote and RequestLabel remain only so old published snapshots keep
// the same documented wire compatibility. Classifiers and labels have no
// writer and no projection into any board model.
type RequestQuote struct {
	MessageKey string `json:"message_key"`
	Field      string `json:"field"`
	Text       string `json:"text"`
}

type RequestLabel struct {
	MessageKey     string        `json:"message_key"`
	EvidenceDigest string        `json:"evidence_digest"`
	Classifier     string        `json:"classifier"`
	Value          string        `json:"value"`
	Quote          *RequestQuote `json:"quote,omitempty"`
}

func RequestLabelKey(messageKey, digest, classifier string) string {
	b, _ := json.Marshal([3]string{messageKey, digest, classifier})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
