//go:build darwin

package passkey

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	keychainService = "io.github.avivsinai.amq-board.passkey"
	keychainAccount = "board-signoff"
	securityTool    = "/usr/bin/security"
)

type keychainStore struct{ executable string }

func platformStore() Store {
	executable, err := os.Executable()
	if err == nil {
		executable, _ = filepath.EvalSymlinks(executable)
	}
	return keychainStore{executable: executable}
}

func (k keychainStore) Load(ctx context.Context) (Metadata, error) {
	raw, err := k.run(ctx, "find-generic-password", "-a", keychainAccount, "-s", keychainService, "-w")
	if err != nil {
		return Metadata{}, err
	}
	return decodeMetadata(bytes.TrimSpace(raw))
}

func (k keychainStore) Save(ctx context.Context, m Metadata) error {
	if k.executable == "" {
		return errors.New("cannot bind the Keychain ACL to the amq-board executable")
	}
	if err := m.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = k.run(ctx, keychainSaveArgs(k.executable, hex.EncodeToString(raw))...)
	return err
}

func keychainSaveArgs(executable, encodedMetadata string) []string {
	return []string{"add-generic-password", "-a", keychainAccount, "-s", keychainService,
		"-X", encodedMetadata, "-T", "", "-T", executable, "-U"}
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
	out, err := cmd.CombinedOutput()
	if err == nil {
		return out, nil
	}
	text := strings.TrimSpace(string(out))
	if strings.Contains(text, "could not be found") {
		return nil, ErrNoKey
	}
	if text == "" {
		text = err.Error()
	}
	return nil, fmt.Errorf("keychain access failed: %s", text)
}
