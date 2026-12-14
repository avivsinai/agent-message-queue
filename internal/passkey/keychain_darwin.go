//go:build darwin

package passkey

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

const (
	keychainService = "io.github.avivsinai.amq-board.passkey"
	keychainAccount = "board-signoff"
	securityTool    = "/usr/bin/security"
)

type keychainStore struct{}

func platformStore() Store { return keychainStore{} }

func (k keychainStore) Load(ctx context.Context) (Metadata, error) {
	raw, err := k.run(ctx, "find-generic-password", "-a", keychainAccount, "-s", keychainService, "-w")
	if err != nil {
		return Metadata{}, err
	}
	return decodeMetadata(bytes.TrimSpace(raw))
}

func (k keychainStore) Save(ctx context.Context, m Metadata) error {
	if err := m.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = k.run(ctx, keychainSaveArgs(hex.EncodeToString(raw))...)
	return err
}

func keychainSaveArgs(encodedMetadata string) []string {
	return []string{"add-generic-password", "-a", keychainAccount, "-s", keychainService,
		"-X", encodedMetadata, "-U"}
}

func (k keychainStore) Delete(ctx context.Context) error {
	_, err := k.run(ctx, "delete-generic-password", "-a", keychainAccount, "-s", keychainService)
	return err
}

func decodeMetadata(raw []byte) (Metadata, error) {
	var m Metadata
	if err := json.Unmarshal(raw, &m); err != nil {
		return Metadata{}, fmt.Errorf("passkey metadata does not decode: %w", err)
	}
	if err := m.Validate(); err != nil {
		return Metadata{}, err
	}
	return m, nil
}

func (k keychainStore) run(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, securityTool, args...)
	out, err := cmd.Output()
	if err == nil {
		return out, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 44 {
		return nil, ErrNoKey
	}
	var text string
	if errors.As(err, &exitErr) {
		text = strings.TrimSpace(string(exitErr.Stderr))
	}
	if text == "" {
		text = err.Error()
	}
	return nil, fmt.Errorf("keychain access failed: %s", text)
}
