package launch

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const approvedResumeDeclarationLimit = 1 << 20

// SaveApprovedResumeTrust gives an unchanged team declaration the ordinary
// launch trust used by later resumes. The caller must already have verified
// the owner's signed approval and confirmed that every seat finished startup.
// The dry run supplies the current resume digest; both its declaration digest
// and a fresh parse of the declaration must match the approved bytes.
func SaveApprovedResumeTrust(ctx context.Context, projectRoot, sessionRoot, session, expectedDeclarationDigest string,
	validateDeclaration func() error,
	run func(context.Context, string, []string) ([]byte, error)) error {
	if run == nil || !filepath.IsAbs(projectRoot) || !filepath.IsAbs(sessionRoot) ||
		!canonicalSessionPattern.MatchString(session) || strings.HasPrefix(session, "-") || !validDigest(expectedDeclarationDigest) {
		return fmt.Errorf("approved resume target or declaration is invalid")
	}
	raw, runErr := run(ctx, projectRoot, []string{"amq", "launch", "--session", session, "--dry-run", "--json"})
	if err := ctx.Err(); err != nil {
		return err
	}
	var result ReconcileResult
	if err := json.Unmarshal(raw, &result); err != nil {
		if runErr != nil {
			return fmt.Errorf("resume declaration dry-run: %w", runErr)
		}
		return fmt.Errorf("decode resume declaration dry-run: %w", err)
	}
	// The signed approval may replace this one trust refusal. Every other
	// dry-run error fails closed, even when stdout contains a plausible result.
	if runErr != nil && result.Reason != "untrusted_config_digest" {
		return fmt.Errorf("resume declaration dry-run: %w", runErr)
	}
	if !validDigest(result.SemanticDigest) {
		return fmt.Errorf("resume declaration dry-run has no current digest")
	}
	if !validDigest(result.DeclarationDigest) {
		return fmt.Errorf("resume declaration dry-run has no declaration digest")
	}
	declarationPath := filepath.Join(projectRoot, ".amq", "launch.json")
	declaration, err := fsq.ReadRegularNoFollowBounded(declarationPath, approvedResumeDeclarationLimit)
	if err != nil {
		return fmt.Errorf("read approved resume declaration: %w", err)
	}
	config, err := ParseProjectConfig(declarationPath, declaration)
	if err != nil {
		return fmt.Errorf("parse approved resume declaration: %w", err)
	}
	currentDeclarationDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(declaration))
	if subtle.ConstantTimeCompare([]byte(result.DeclarationDigest), []byte(expectedDeclarationDigest)) != 1 ||
		subtle.ConstantTimeCompare([]byte(currentDeclarationDigest), []byte(expectedDeclarationDigest)) != 1 {
		return fmt.Errorf("resume declaration digest does not match approved bytes")
	}
	// Recheck every declaration file after the dry run. A launcher preference
	// can change the semantic plan without changing .amq/launch.json itself.
	if validateDeclaration != nil {
		if err := validateDeclaration(); err != nil {
			return err
		}
	}
	stateDir, err := DefaultLaunchStateDir()
	if err != nil {
		return err
	}
	store, err := OpenSessionTrustStore(stateDir, projectRoot, "", sessionRoot)
	if err != nil {
		return err
	}
	return store.ReplaceWithFacts(TrustRecord{SemanticDigest: result.SemanticDigest}, declarationTrustFacts(config))
}
