package format

import (
	"fmt"
	"strings"
)

// CommitID is a validated full git commit object id. Its representation is
// unexported and it can only be constructed by ParseCommitID, so a short or
// malformed token can never become a CommitID. The zero value is unset and
// never equals any CommitID, including another zero value.
//
// Comparison is exact: a 40-hex SHA-1 never matches a 64-hex SHA-256 with the
// same prefix, and no prefix matching is performed.
type CommitID struct {
	oid string
}

// ParseCommitID validates s as a full hex commit id (SHA-1 40 or SHA-256 64)
// and returns its canonical lowercase form. Hex letters may be upper- or
// lowercase on input; they are normalized to lowercase. Any other input —
// empty, a short token, or non-hex — returns a typed refusal and the zero
// CommitID.
func ParseCommitID(s string) (CommitID, error) {
	if len(s) != 40 && len(s) != 64 {
		return CommitID{}, fmt.Errorf("commit id must be a full 40- or 64-hex object id, got %d characters", len(s))
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return CommitID{}, fmt.Errorf("commit id must be hexadecimal, got %q", s)
		}
	}
	return CommitID{oid: strings.ToLower(s)}, nil
}

// CommitIDFromOID returns the CommitID for a wire-validated full lowercase OID.
// It is the identity when s already satisfies IsValidCommitOID and a typed
// refusal otherwise, so call sites that hold a strict wire string need not
// re-validate case.
func CommitIDFromOID(s string) (CommitID, error) {
	if !IsValidCommitOID(s) {
		return CommitID{}, fmt.Errorf("commit id must be a full lowercase hex object id, got %q", s)
	}
	return CommitID{oid: s}, nil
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
