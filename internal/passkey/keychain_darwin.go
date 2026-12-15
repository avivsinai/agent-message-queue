//go:build darwin

package passkey

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os/exec"
	"slices"
	"strings"
)

const (
	keychainService       = "io.github.avivsinai.amq-board.passkey"
	keychainAccountPrefix = "board-signoff-"
	securityTool          = "/usr/bin/security"
)

type keychainStore struct {
	account  string
	security string
}

func platformStore(profileID string) Store {
	return keychainStore{account: keychainAccountPrefix + profileID, security: securityTool}
}

func (k keychainStore) checkProfile() error {
	if k.account == "" || k.account == keychainAccountPrefix || k.security == "" {
		return errors.New("passkey profile is required")
	}
	return nil
}

func (k keychainStore) Load(ctx context.Context) (Metadata, error) {
	raw, err := k.run(ctx, "find-generic-password", "-a", k.account, "-s", keychainService, "-w")
	if err != nil {
		return Metadata{}, err
	}
	return decodeMetadata(bytes.TrimSpace(raw))
}

func (k keychainStore) Create(ctx context.Context, m Metadata) error {
	return k.save(ctx, m, false)
}

func (k keychainStore) Save(ctx context.Context, m Metadata) error {
	return k.save(ctx, m, true)
}

func (k keychainStore) save(ctx context.Context, m Metadata, update bool) error {
	if err := m.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	// The argv holds public metadata only, so process listings expose no secret.
	_, err = k.run(ctx, keychainSaveArgs(k.account, hex.EncodeToString(raw), update)...)
	return err
}

func keychainSaveArgs(account, encodedMetadata string, update bool) []string {
	args := []string{"add-generic-password", "-a", account, "-s", keychainService, "-X", encodedMetadata}
	if update {
		args = append(args, "-U")
	}
	return args
}

func (k keychainStore) Delete(ctx context.Context) error {
	_, err := k.run(ctx, "delete-generic-password", "-a", k.account, "-s", keychainService)
	return err
}

func decodeMetadata(raw []byte) (Metadata, error) {
	var m Metadata
	if err := json.Unmarshal(raw, &m); err != nil {
		return Metadata{}, ErrDecodeFailed
	}
	if err := m.Validate(); err != nil {
		return Metadata{}, ErrDecodeFailed
	}
	return m, nil
}

func (k keychainStore) run(ctx context.Context, args ...string) ([]byte, error) {
	if err := k.checkProfile(); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, k.security, args...)
	out, err := cmd.Output()
	if err == nil {
		return out, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 44 {
		return nil, ErrNoKey
	}
	if args[0] == "add-generic-password" && !slices.Contains(args, "-U") {
		var text string
		if errors.As(err, &exitErr) {
			text = string(exitErr.Stderr)
		}
		if strings.Contains(text, "already exists") {
			return nil, ErrItemExists
		}
	}
	return nil, ErrKeychainRefused
}
