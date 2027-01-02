package boardcontract

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"net/url"
	"strings"
)

// SignoffChallenge returns the WebAuthn bytes that bind one answer and nonce.
func SignoffChallenge(item, option, bodyDigest, nonce string) []byte {
	hash := sha256.New()
	_, _ = hash.Write([]byte("amq-board/signoff-v1\x00"))
	for _, field := range []string{nonce, item, option, bodyDigest} {
		_ = binary.Write(hash, binary.BigEndian, uint32(len(field)))
		_, _ = hash.Write([]byte(field))
	}
	return hash.Sum(nil)
}

// SignoffRootDigest binds an action to its queue.
func SignoffRootDigest(rootID string, action []byte) string {
	bound := binary.BigEndian.AppendUint32(nil, uint32(len(rootID)))
	bound = append(append(bound, rootID...), action...)
	sum := sha256.Sum256(bound)
	return hex.EncodeToString(sum[:])
}

// ValidOwnerActionID reports whether id is safe as an owner-action filename.
func ValidOwnerActionID(id string) bool {
	if len(id) != 23 || id[:2] != "A-" || id[10] != '-' {
		return false
	}
	for i := 2; i < len(id); i++ {
		if i != 10 && (id[i] < '0' || id[i] > '9') && (id[i] < 'a' || id[i] > 'f') {
			return false
		}
	}
	return true
}

// ValidSHA256Digest reports whether digest is lowercase SHA-256 syntax.
func ValidSHA256Digest(digest string) bool {
	if len(digest) != len("sha256:")+64 || !strings.HasPrefix(digest, "sha256:") {
		return false
	}
	_, err := hex.DecodeString(strings.TrimPrefix(digest, "sha256:"))
	return err == nil && digest == strings.ToLower(digest)
}

// SignoffHost returns the relying party of a page origin.
func SignoffHost(origin string) string {
	parsed, err := url.Parse(origin)
	if err != nil {
		return ""
	}
	return parsed.Hostname()
}
