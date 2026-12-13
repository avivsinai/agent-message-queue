package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

const (
	applyDropRelDir    = "bridge/drop"
	maxApplyFileSize   = 16 * 1024 * 1024
	applyReceiptRelDir = "bridge/receipts"
)

type ReceiptStage string

const ReceiptDestinationMaildirCommit ReceiptStage = "destination_maildir_committed"

// Receipt records one durable local apply outcome.
type Receipt struct {
	Stage           ReceiptStage `json:"stage"`
	TransferID      string       `json:"transfer_id"`
	PayloadSHA256   string       `json:"payload_sha256"`
	Replayed        bool         `json:"replayed,omitempty"`
	SourceMessageID string       `json:"source_message_id,omitempty"`
	CommittedPath   string       `json:"committed_path,omitempty"`
	EmittedAt       string       `json:"emitted_at"`
}

// runApplyFile authenticates one complete envelope dropped under the local
// bridge drop directory, applies it to the receiver-owned Maildir, and emits
// a local destination_maildir_committed receipt. It never contacts a
// remote service or executes anything from the envelope.
func runApplyFile(args []string) error {
	fs := flag.NewFlagSet("amq-bridge apply-file", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	rootFlag := fs.String("root", os.Getenv(sessionpin.EnvRoot), "local AMQ root")
	fileFlag := fs.String("file", "", "complete envelope file under <root>/bridge/drop")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return usageError("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if strings.TrimSpace(*rootFlag) == "" {
		return usageError("--root is required")
	}
	if strings.TrimSpace(*fileFlag) == "" {
		return usageError("--file is required")
	}

	rootPath, err := filepath.Abs(strings.TrimSpace(*rootFlag))
	if err != nil {
		return fmt.Errorf("resolve bridge root: %w", err)
	}
	fileRel, err := applyFileRelPath(rootPath, *fileFlag)
	if err != nil {
		return err
	}
	identity, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		return err
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, identity)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	// apply-file writes to the local inbox: admit before any mutation.
	admission, err := zapgate.Admit(rootPath)
	if err != nil {
		return err
	}
	defer admission.Release()

	raw, err := readApplyFile(root, fileRel)
	if err != nil {
		return fmt.Errorf("read dropped envelope %s: %w", root.DisplayPath(fileRel), err)
	}
	env, err := bridge.UnmarshalEnvelope(raw)
	if err != nil {
		return fmt.Errorf("parse dropped envelope %s: %w", root.DisplayPath(fileRel), err)
	}
	localHost, err := bridge.LoadHostIDFromDeliveryRoot(root)
	if err != nil {
		return err
	}
	destHost, destAgent, err := bridge.ParseAlias(env.DestAlias)
	if err != nil {
		return err
	}
	if destHost != localHost {
		return fmt.Errorf("bridge dest_alias host %q is not local host-id %q", destHost, localHost)
	}
	public, generation, err := bridge.LoadTrustedFromDeliveryRoot(root, env.SourceHost)
	if err != nil {
		return fmt.Errorf("authenticate source host %q: %w", env.SourceHost, err)
	}
	if err := bridge.VerifyEnvelope(env, public, generation); err != nil {
		return fmt.Errorf("authenticate transfer %s: %w", env.TransferID, err)
	}
	// Route through the owning-layer transfer ledger. The destination alias
	// keys legacy shares. NOTE: this covers ledgers written since the
	// ledger existed; a pre-ledger delivery whose artifacts were cleaned up
	// cannot be reconstructed and a redelivery of it is treated as fresh.
	ledger, err := bridge.NewTransferLedger(root, env.DestAlias)
	if err != nil {
		return fmt.Errorf("open transfer ledger: %w", err)
	}
	applyOutcome, err := bridge.ApplyWithLedger(ledger, root, localHost, destAgent, env)
	if err != nil {
		return fmt.Errorf("apply transfer %s: %w", env.TransferID, err)
	}
	if applyOutcome.State == bridge.LedgerUncertain {
		return fmt.Errorf("transfer %s is uncertain in the transfer ledger: %s", env.TransferID, applyOutcome.Evidence)
	}
	if applyOutcome.State != bridge.LedgerCommitted {
		if applyOutcome.Reason == bridge.LedgerReasonConflict {
			// A same-key/different-digest arrival: the committed winner is
			// immutable and this copy is refused without touching receipts.
			return fmt.Errorf("transfer %s refused: transfer_conflict (committed result for this key belongs to a different payload)", env.TransferID)
		}
		return fmt.Errorf("transfer %s ended in ledger state %q (reason %q)", env.TransferID, applyOutcome.State, applyOutcome.Reason)
	}
	receipt := Receipt{
		Stage:           ReceiptDestinationMaildirCommit,
		TransferID:      env.TransferID,
		PayloadSHA256:   env.PayloadSHA256,
		Replayed:        applyOutcome.Replayed,
		SourceMessageID: env.SourceMessageID,
		CommittedPath:   applyOutcome.Path,
		EmittedAt:       time.Now().UTC().Format(time.RFC3339Nano),
	}
	if err := writeBridgeReceipt(root, applyReceiptRelDir, receipt); err != nil {
		return fmt.Errorf("write destination receipt for %s: %w", env.TransferID, err)
	}
	return json.NewEncoder(os.Stdout).Encode(receipt)
}

func applyFileRelPath(rootPath, rawPath string) (string, error) {
	path := strings.TrimSpace(rawPath)
	if path == "" {
		return "", usageError("--file is required")
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(rootPath, path)
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve dropped envelope: %w", err)
	}
	dropPath := filepath.Join(rootPath, applyDropRelDir)
	rel, err := filepath.Rel(dropPath, path)
	if err != nil {
		return "", fmt.Errorf("resolve dropped envelope: %w", err)
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("dropped envelope must be under %s", dropPath)
	}
	return filepath.Join(applyDropRelDir, rel), nil
}

func readApplyFile(root *fsq.DeliveryRoot, rel string) ([]byte, error) {
	file, info, err := root.OpenRegularNoFollow(rel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	if info.Size() > maxApplyFileSize {
		return nil, fmt.Errorf("envelope exceeds %d bytes", maxApplyFileSize)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxApplyFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxApplyFileSize {
		return nil, fmt.Errorf("envelope exceeds %d bytes", maxApplyFileSize)
	}
	return data, nil
}

func writeBridgeReceipt(root *fsq.DeliveryRoot, receiptRelDir string, receipt Receipt) error {
	if receipt.EmittedAt == "" {
		receipt.EmittedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	data, err := json.MarshalIndent(receipt, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	filename := receiptFilename(receipt.TransferID, receipt.Stage)
	path := filepath.Join(receiptRelDir, filename)
	if _, err := root.WriteFileExclusive(receiptRelDir, filename, data, 0o600); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrExist) {
		return err
	}
	existing, err := root.ReadRegularNoFollow(path)
	if err != nil {
		return err
	}
	var prior Receipt
	if err := json.Unmarshal(existing, &prior); err != nil {
		return fmt.Errorf("parse existing receipt %s: %w", root.DisplayPath(path), err)
	}
	if prior.Stage != receipt.Stage || prior.TransferID != receipt.TransferID || !strings.EqualFold(prior.PayloadSHA256, receipt.PayloadSHA256) {
		return fmt.Errorf("receipt %s conflicts with transfer", root.DisplayPath(path))
	}
	return nil
}

func receiptFilename(transferID string, stage ReceiptStage) string {
	return transferID + "__" + string(stage) + ".json"
}
