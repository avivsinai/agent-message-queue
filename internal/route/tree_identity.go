package route

import (
	"fmt"
	"os"
	"strings"
)

// TreeRelation is a physical-filesystem relationship. Unknown is deliberately
// distinct from Different: callers must choose whether unverifiable identity is
// advisory or authority-bearing instead of accidentally collapsing failures.
type TreeRelation uint8

// Identity tokens are a pathname snapshot. ABA reuse (delete/recreate of a
// directory with the same file ID beneath an untrusted ancestor) remains an
// accepted single-user residual.

const (
	TreeRelationUnknown TreeRelation = iota
	TreeRelationSame
	TreeRelationDifferent
)

func (r TreeRelation) String() string {
	switch r {
	case TreeRelationSame:
		return "Same"
	case TreeRelationDifferent:
		return "Different"
	default:
		return "Unknown"
	}
}

// resolveTree returns the absolute path and the file information of the
// existing directory that path names.
func (w Walker) resolveTree(path string) (string, os.FileInfo, error) {
	if strings.TrimSpace(path) == "" {
		return "", nil, fmt.Errorf("empty tree path")
	}
	path = absPath(w.ResolveRoot(path))
	info, err := os.Stat(path)
	if err != nil {
		return "", nil, err
	}
	if !info.IsDir() {
		return "", nil, fmt.Errorf("tree path is not a directory: %s", path)
	}
	return path, info, nil
}

// TreeIdentityToken returns an opaque, versioned, platform-tagged
// identity. Consumers must compare it through VerifyTreeIdentityToken and must
// not parse or persist assumptions about its payload encoding.
func (w Walker) TreeIdentityToken(path string) (string, error) {
	path, info, err := w.resolveTree(path)
	if err != nil {
		return "", err
	}
	return platformTreeIdentityToken(path, info)
}

// TreeIdentityTokenInfo is the identity token of the directory info
// describes.
func TreeIdentityTokenInfo(info os.FileInfo) (string, error) {
	return platformTreeIdentityToken("", info)
}

// RelateTrees compares the physical identity of two directories that exist
// now. It also works where a directory has no identity token (Windows): Same
// does not mean that TreeIdentityToken succeeds.
func (w Walker) RelateTrees(a, b string) TreeRelation {
	left, _, leftErr := w.resolveTree(a)
	right, _, rightErr := w.resolveTree(b)
	if leftErr != nil || rightErr != nil {
		return TreeRelationUnknown
	}
	// Authority decisions must use the platform identity, not os.SameFile's
	// potentially lossy FileInfo comparison (notably on Windows/ReFS).
	return platformRelateTrees(left, right)
}

// VerifyTreeIdentityToken compares path with a token from TreeIdentityToken.
func (w Walker) VerifyTreeIdentityToken(path, token string) TreeRelation {
	if !ValidTreeIdentityToken(token) {
		return TreeRelationUnknown
	}
	current, err := w.TreeIdentityToken(path)
	if err != nil {
		return TreeRelationUnknown
	}
	if current == token {
		return TreeRelationSame
	}
	return TreeRelationDifferent
}

// VerifyTreeIdentityInfo compares the directory info describes with a token.
func VerifyTreeIdentityInfo(info os.FileInfo, token string) TreeRelation {
	if info == nil || !ValidTreeIdentityToken(token) {
		return TreeRelationUnknown
	}
	current, err := platformTreeIdentityToken("", info)
	if err != nil {
		return TreeRelationUnknown
	}
	if current == token {
		return TreeRelationSame
	}
	return TreeRelationDifferent
}

// SameTreeIdentity reports whether a and b name the same directory.
func (w Walker) SameTreeIdentity(a, b string) bool {
	return w.RelateTrees(a, b) == TreeRelationSame
}

// ValidTreeIdentityToken reports whether token is a well-formed identity of
// this platform.
func ValidTreeIdentityToken(token string) bool {
	return validPlatformTreeIdentityToken(token)
}
