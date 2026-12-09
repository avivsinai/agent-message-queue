package launch

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const executionTrustDigestVersion = 1

// ExecutionTrustDigestWithAuthority binds the static provider plan to the
// session root in which the plan will be emitted. The plan digest alone cannot
// distinguish a selector-free launch after default_session changes. An empty
// authorityDigest keeps the pre-authority digest.
func ExecutionTrustDigestWithAuthority(plan Plan, session string, root *fsq.DeliveryRoot, authorityDigest string) (string, error) {
	planDigest, err := plan.TrustSemanticDigest()
	if err != nil {
		return "", err
	}
	return pinnedTrustDigest(planDigest, session, root, authorityDigest)
}

func pinnedTrustDigest(planDigest, session string, root *fsq.DeliveryRoot, authorityDigest string) (string, error) {
	if !canonicalSessionPattern.MatchString(session) || strings.HasPrefix(session, "-") {
		return "", fmt.Errorf("invalid trust session %q", session)
	}
	if root == nil {
		return "", fmt.Errorf("missing pinned session root")
	}
	if err := root.VerifyBase(); err != nil {
		return "", err
	}
	rootPath, err := filepath.Abs(root.Base())
	if err != nil {
		return "", err
	}
	rootPath, err = filepath.EvalSymlinks(rootPath)
	if err != nil {
		return "", fmt.Errorf("resolve trust session root: %w", err)
	}
	rootIdentity, err := stableTreeIdentityInfo(root.FileInfo())
	if err != nil {
		return "", fmt.Errorf("resolve trust session-root identity: %w", err)
	}
	return executionTrustDigestWithAuthority(planDigest, session, rootPath, rootIdentity, authorityDigest, nil)
}

// PrepareTrustDigestWithAuthority binds a nonce-free plan digest to the
// canonical target and its physical identity. For an absent session,
// rootIdentity is a stable intended-child identity derived from the pinned
// parent and child name. onLiveKeep is sorted handles with explicit keep;
// empty preserves the v0.61 digest. An empty authorityDigest keeps the
// pre-authority digest.
func PrepareTrustDigestWithAuthority(planDigest, session, rootPath, rootIdentity, authorityDigest string, onLiveKeep []string) (string, error) {
	if !validDigest(planDigest) {
		return "", fmt.Errorf("invalid prepare plan digest")
	}
	if !canonicalSessionPattern.MatchString(session) || strings.HasPrefix(session, "-") {
		return "", fmt.Errorf("invalid trust session %q", session)
	}
	if strings.TrimSpace(rootPath) == "" || strings.TrimSpace(rootIdentity) == "" {
		return "", fmt.Errorf("prepare trust target identity is incomplete")
	}
	canonicalRoot, err := resolvedPath(rootPath)
	if err != nil {
		return "", fmt.Errorf("resolve prepare trust session root: %w", err)
	}
	return executionTrustDigestWithAuthority(planDigest, session, canonicalRoot, rootIdentity, authorityDigest, onLiveKeep)
}

func executionTrustDigestWithAuthority(planDigest, session, rootPath, rootIdentity, authorityDigest string, onLiveKeep []string) (string, error) {
	legacy, err := executionTrustDigest(planDigest, session, rootPath, rootIdentity, onLiveKeep)
	if err != nil || authorityDigest == "" {
		return legacy, err
	}
	if !validDigest(authorityDigest) {
		return "", fmt.Errorf("invalid base-root authority digest")
	}
	return digestCanonical(struct {
		Version         int    `json:"version"`
		LegacyDigest    string `json:"legacy_digest"`
		AuthorityDigest string `json:"authority_digest"`
	}{Version: 2, LegacyDigest: legacy, AuthorityDigest: authorityDigest})
}

func executionTrustDigest(planDigest, session, rootPath, rootIdentity string, onLiveKeep []string) (string, error) {
	keep := slices.Clone(onLiveKeep)
	slices.Sort(keep)
	canonical, err := json.Marshal(struct {
		Version      int      `json:"version"`
		PlanDigest   string   `json:"plan_digest"`
		Session      string   `json:"session"`
		RootPath     string   `json:"root_path"`
		RootIdentity string   `json:"root_identity"`
		OnLiveKeep   []string `json:"on_live_keep,omitempty"`
	}{
		Version: executionTrustDigestVersion, PlanDigest: planDigest,
		Session: session, RootPath: filepath.Clean(rootPath), RootIdentity: fsq.PersistedTreeKey(rootPath, rootIdentity),
		OnLiveKeep: keep,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}
