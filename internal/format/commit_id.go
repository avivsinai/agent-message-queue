package format

import (
	"errors"
	"strings"
)

// ErrInvalidCommitID is the typed refusal returned when a value cannot be
// parsed as a full commit object id. Callers match it with errors.Is; the
// wrapped detail never echoes the raw malformed value.
var ErrInvalidCommitID = errors.New("invalid commit id")

// CommitID is a validated full git commit object id. Its representation is
// unexported and it can only be constructed by ParseCommitID, so a short or
// malformed token can never become a CommitID. The zero value is unset and
// never equals any CommitID, including another zero value.
//
// Comparison is exact and length-aware: a 40-hex SHA-1 never matches a 64-hex
// SHA-256 with the same prefix, and no prefix matching is performed.
type CommitID struct {
	oid string
}

// validCommitOID reports whether s is a full hex object id (SHA-1 40 or
// SHA-256 64). It is the shared length-and-charset check used by both the
// case-insensitive parser and the strict lowercase wire validator.
func validCommitOID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

// IsValidCommitOID reports whether s is a full lowercase hex SHA-1 (40) or SHA-256 (64) OID.
func IsValidCommitOID(s string) bool {
	if !validCommitOID(s) {
		return false
	}
	// The wire form is strict lowercase; validCommitOID accepts either case.
	return s == strings.ToLower(s)
}

// ParseCommitID validates s as a full hex commit id and returns its canonical
// lowercase form. Hex letters may be upper- or lowercase on input; they are
// normalized to lowercase. Any other input — empty, a short token, or non-hex —
// returns the zero CommitID and an error wrapping ErrInvalidCommitID. The raw
// malformed value is not echoed.
func ParseCommitID(s string) (CommitID, error) {
	if !validCommitOID(s) {
		return CommitID{}, ErrInvalidCommitID
	}
	return CommitID{oid: strings.ToLower(s)}, nil
}

// String returns the canonical lowercase full object id, or "" when unset.
func (c CommitID) String() string { return c.oid }

// IsZero reports whether the CommitID is unset.
func (c CommitID) IsZero() bool { return c.oid == "" }

// Equal reports whether two CommitIDs are the same object id. It is exact and
// length-aware, and returns false when either side is unset, so a zero value
// never matches another zero value.
func (c CommitID) Equal(other CommitID) bool {
	if c.oid == "" || other.oid == "" {
		return false
	}
	return c.oid == other.oid
}

// CommitIDsEqual reports whether two raw strings are the same full commit
// object id. Both sides are parsed as CommitIDs; a short or malformed token on
// either side yields false, so an unvalidated or abbreviated value never counts
// as the reviewed or landing head. Comparison is exact and length-aware.
//
// Use this at every exact-head comparison instead of == on raw strings: it is
// case-insensitive on input (prose may carry either case) and refuses to match
// when either value is not a full object id.
func CommitIDsEqual(a, b string) bool {
	ca, errA := ParseCommitID(a)
	cb, errB := ParseCommitID(b)
	if errA != nil || errB != nil {
		return false
	}
	return ca.Equal(cb)
}
