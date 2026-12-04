package launch

import (
	"errors"
	"fmt"
	"os"
)

// LoadFleet reads the fleet file at path, a declaration in the format of
// .amq/launch.json, and parses it as the declaration at declarationPath: its
// seats' roles resolve in that project, and the result passes every check of
// that project's own declaration. Every refusal names the fleet file.
func LoadFleet(path, declarationPath string) (ProjectConfig, error) {
	data, resolved, err := readResolvedFile("fleet file", path)
	if errors.Is(err, os.ErrNotExist) {
		return ProjectConfig{}, fmt.Errorf("read fleet file %s: %w", path, os.ErrNotExist)
	}
	if err != nil {
		return ProjectConfig{}, err
	}
	label := "fleet file " + path
	if resolved != path {
		label = fmt.Sprintf("fleet file %s (read from %s)", path, resolved)
	}
	cfg, err := ParseProjectConfig(declarationPath, data)
	if err != nil {
		return ProjectConfig{}, fmt.Errorf("%s: %w", label, err)
	}
	return cfg, nil
}
