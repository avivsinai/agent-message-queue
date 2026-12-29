package format

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// OwnerProofKey is the header context key that states how the owner proved
// an answer. Only the owner write paths set it. It informs the reader and
// grants nothing: every gate checks its own proof.
const OwnerProofKey = "owner_proof"

// Surfaces on which the owner answers.
const (
	OwnerSurfaceBoard    = "board"
	OwnerSurfaceTerminal = "terminal"
	OwnerSurfaceChat     = "chat"
)

// Proofs that an owner write path checked.
const (
	OwnerProofPasskey   = "passkey"
	OwnerProofClick     = "click"
	OwnerProofTerminal  = "terminal"
	OwnerProofSignature = "signature"
)

const ownerProofKeyMax = 64

// OwnerProof states on which surface the owner answered and what that surface
// checked. Key is the name of the passkey, when it has one.
type OwnerProof struct {
	Surface string `json:"surface"`
	Proof   string `json:"proof"`
	Key     string `json:"key,omitempty"`
}

// Validate refuses a proof that its surface does not check.
func (p OwnerProof) Validate() error {
	switch [2]string{p.Surface, p.Proof} {
	case [2]string{OwnerSurfaceBoard, OwnerProofPasskey}:
	case [2]string{OwnerSurfaceBoard, OwnerProofClick},
		[2]string{OwnerSurfaceTerminal, OwnerProofTerminal},
		[2]string{OwnerSurfaceChat, OwnerProofSignature}:
		if p.Key != "" {
			return fmt.Errorf("context.%s.key names a passkey; this proof has none", OwnerProofKey)
		}
	default:
		return fmt.Errorf("context.%s: %q is not a proof of the surface %q", OwnerProofKey, p.Proof, p.Surface)
	}
	if !utf8.ValidString(p.Key) || utf8.RuneCountInString(p.Key) > ownerProofKeyMax || strings.ContainsFunc(p.Key, func(r rune) bool { return IsControl(r) || IsBidiControl(r) }) {
		return fmt.Errorf("context.%s.key must be one printable line of at most %d characters", OwnerProofKey, ownerProofKeyMax)
	}
	return nil
}

// ParseOwnerProof returns the owner proof in a header context, if it has one.
func ParseOwnerProof(context map[string]any) (OwnerProof, bool, error) {
	if !HasContextKeyFold(context, OwnerProofKey) {
		return OwnerProof{}, false, nil
	}
	fields, ok := context[OwnerProofKey].(map[string]any)
	if !ok {
		return OwnerProof{}, false, fmt.Errorf("context.%s must be one object", OwnerProofKey)
	}
	for name := range fields {
		if name != "surface" && name != "proof" && name != "key" {
			return OwnerProof{}, false, fmt.Errorf("context.%s: unknown field %q", OwnerProofKey, name)
		}
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return OwnerProof{}, false, err
	}
	var proof OwnerProof
	if err := json.Unmarshal(raw, &proof); err != nil {
		return OwnerProof{}, false, fmt.Errorf("context.%s: %w", OwnerProofKey, err)
	}
	return proof, true, proof.Validate()
}

// WithOwnerProof returns context with the owner proof in it.
func WithOwnerProof(context map[string]any, proof OwnerProof) map[string]any {
	if context == nil {
		context = map[string]any{}
	}
	context[OwnerProofKey] = proof
	return context
}
