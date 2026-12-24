package agy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	pluginDirName  = "amq-owner"
	pluginMarker   = ".amq-owner-plugin"
	pluginCommand  = "amq-owner-hook"
	PluginMissing  = "missing"
	PluginCurrent  = "current"
	PluginStale    = "stale"
	pluginMarkerV1 = "1\n"
	pluginSchema   = "https://agent-plugins.org/schemas/1.1.0/plugin.schema.json"
	hooksSchema    = "https://agent-plugins.org/schemas/1.1.0/hooks.schema.json"
)

type pluginFile struct {
	name string
	data []byte
	mode os.FileMode
}

// PromptPlugin describes the user-level AMQ plugin without changing it.
type PromptPlugin struct {
	State   string
	Dir     string
	Command string
}

func pluginDir(home string) (string, error) {
	if home == "" || !filepath.IsAbs(home) || filepath.Clean(home) != home {
		return "", errors.New("a clean absolute home is required")
	}
	return filepath.Join(home, ".gemini", "config", "plugins", pluginDirName), nil
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

// promptPluginFiles is in installation order. agy runs the plugin only through
// hooks.json, so that file comes last on install and leaves first on uninstall.
func promptPluginFiles(executable string) []pluginFile {
	manifest, _ := json.MarshalIndent(map[string]any{
		"$schema":     pluginSchema,
		"name":        pluginDirName,
		"version":     "1.0.0",
		"description": "AMQ owner-input evidence capture",
	}, "", "  ")
	hooks, _ := json.MarshalIndent(map[string]any{
		"$schema": hooksSchema,
		"hooks": map[string]any{
			"UserPromptSubmit": []any{map[string]any{"command": "./" + pluginCommand}},
		},
	}, "", "  ")
	wrapper := "#!/bin/sh\nif [ ! -x " + shellQuote(executable) + " ]; then\n  exit 0\nfi\nif ! " + shellQuote(executable) + " agy prompt-hook </dev/null >/dev/null 2>&1; then\n  exit 0\nfi\nexec " + shellQuote(executable) + " agy prompt-hook \"$@\"\n"
	return []pluginFile{
		{name: pluginCommand, data: []byte(wrapper), mode: 0o700},
		{name: "plugin.json", data: append(manifest, '\n'), mode: 0o600},
		{name: "hooks.json", data: append(hooks, '\n'), mode: 0o600},
	}
}

func readPluginFile(path string) ([]byte, os.FileInfo, error) {
	f, info, err := fsq.OpenRegularNoFollowBounded(path, 64<<10)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, (64<<10)+1))
	if err != nil || len(raw) > 64<<10 {
		return nil, nil, errors.New("AMQ agy plugin file is unreadable or too large")
	}
	return raw, info, nil
}

func readOwnedMarker(dir string) error {
	raw, _, err := readPluginFile(filepath.Join(dir, pluginMarker))
	if err != nil {
		return fmt.Errorf("AMQ plugin ownership marker is missing: %w", err)
	}
	if string(raw) != pluginMarkerV1 {
		return errors.New("AMQ plugin ownership marker is invalid")
	}
	return nil
}

// inspectPluginDir reports whether the plugin is installed. An empty folder,
// left when an uninstall stopped at its last step, is not an installation.
func inspectPluginDir(home string) (string, bool, error) {
	dir, err := pluginDir(home)
	if err != nil {
		return "", false, err
	}
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return dir, false, nil
	}
	if err != nil {
		return dir, false, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return dir, false, errors.New("AMQ agy plugin path is not a plain directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return dir, false, err
	}
	return dir, len(entries) != 0, nil
}

// InstallPromptPlugin installs or updates only AMQ's user-level agy plugin.
// An existing directory without AMQ's ownership marker is never modified.
func InstallPromptPlugin(home, executable string) (bool, error) {
	if executable == "" || !filepath.IsAbs(executable) {
		return false, errors.New("a stable absolute amq-remote executable is required")
	}
	dir, exists, err := inspectPluginDir(home)
	if err != nil {
		return false, err
	}
	if exists {
		if err := readOwnedMarker(dir); err != nil {
			return false, err
		}
	} else {
		rel := filepath.Join(".gemini", "config", "plugins", pluginDirName, pluginMarker)
		if _, err := fsq.WriteStateFile(home, rel, []byte(pluginMarkerV1), 0o600); err != nil {
			return false, err
		}
	}
	changed := !exists
	for _, want := range promptPluginFiles(executable) {
		path := filepath.Join(dir, want.name)
		current, info, err := readPluginFile(path)
		if err == nil {
			if info.Mode().Perm() == want.mode && bytes.Equal(current, want.data) {
				continue
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return changed, err
		}
		rel := filepath.Join(".gemini", "config", "plugins", pluginDirName, want.name)
		if _, err := fsq.WriteStateFile(home, rel, want.data, want.mode); err != nil {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}

// UninstallPromptPlugin removes only files written by AMQ. It refuses an
// unexpected extra file before changing anything.
func UninstallPromptPlugin(home string) error {
	dir, exists, err := inspectPluginDir(home)
	if err != nil {
		return err
	}
	if exists {
		if err := removePluginFiles(dir); err != nil {
			return err
		}
	}
	if err := os.Remove(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func removePluginFiles(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if err := readOwnedMarker(dir); err != nil {
		return err
	}
	// The marker goes last so an interrupted uninstall stays recognizable.
	var names []string
	for _, file := range promptPluginFiles("/unused") {
		names = append(names, file.name)
	}
	slices.Reverse(names)
	names = append(names, pluginMarker)
	for _, entry := range entries {
		if !slices.Contains(names, entry.Name()) {
			return fmt.Errorf("AMQ agy plugin contains an extra file %q; remove it explicitly before uninstall", entry.Name())
		}
	}
	for _, name := range names {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// InspectPromptPlugin validates AMQ's manifest and hook form. The wrapper is
// checked by doctor's probe, which also detects an old stable binary path.
func InspectPromptPlugin(home string) (PromptPlugin, error) {
	dir, exists, err := inspectPluginDir(home)
	if err != nil {
		return PromptPlugin{}, err
	}
	out := PromptPlugin{State: PluginMissing, Dir: dir, Command: filepath.Join(dir, pluginCommand)}
	if !exists {
		return out, nil
	}
	if err := readOwnedMarker(dir); err != nil {
		return PromptPlugin{}, err
	}
	out.State = PluginStale
	var manifest struct {
		Schema string `json:"$schema"`
		Name   string `json:"name"`
	}
	manifestData, _, err := readPluginFile(filepath.Join(dir, "plugin.json"))
	if err != nil || json.Unmarshal(manifestData, &manifest) != nil || manifest.Schema != pluginSchema || manifest.Name != pluginDirName {
		return out, nil
	}
	var hooks struct {
		Schema string `json:"$schema"`
		Hooks  struct {
			UserPromptSubmit []struct {
				Command string `json:"command"`
			} `json:"UserPromptSubmit"`
		} `json:"hooks"`
	}
	hookData, _, err := readPluginFile(filepath.Join(dir, "hooks.json"))
	if err != nil || json.Unmarshal(hookData, &hooks) != nil {
		return out, nil
	}
	handlers := hooks.Hooks.UserPromptSubmit
	if hooks.Schema != hooksSchema || len(handlers) != 1 || handlers[0].Command != "./"+pluginCommand {
		return out, nil
	}
	info, err := os.Lstat(out.Command)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o100 == 0 {
		return out, nil
	}
	out.State = PluginCurrent
	return out, nil
}
