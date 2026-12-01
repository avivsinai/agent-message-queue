package launch

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	RoleSchema       = 1
	RoleScopeProject = "project"
	RoleScopeUser    = "user"
	rolesDirName     = "roles"
	roleFileSuffix   = ".json"
)

// roleSeatFields are the seat fields a role supplies. A seat that names a
// role sets none of them; it holds only handle, role, cwd and named.
var roleSeatFields = []string{"command", "adapter", "env", "resume_policy", "initial_input", "wrapper"}

// roleFile is the decoded form of a role. Its fields are spelled as in a seat
// entry; handle, cwd, named and role belong to the seat, so the strict decode
// refuses them.
type roleFile struct {
	Schema       int                  `json:"schema"`
	Command      []string             `json:"command"`
	Adapter      string               `json:"adapter"`
	Env          map[string]string    `json:"env,omitempty"`
	ResumePolicy ResumePolicy         `json:"resume_policy"`
	InitialInput *InitialInputRequest `json:"initial_input,omitempty"`
	Wrapper      *Wrapper             `json:"wrapper,omitempty"`
}

// RoleSource is one role a project can name: the role file that a seat
// naming it resolves to, and whether that file is the project's or the user's.
type RoleSource struct {
	Name  string `json:"name"`
	Scope string `json:"scope"`
	Path  string `json:"path"`
}

func userRolesDir() (string, error) {
	home, err := amqhome.Dir()
	if err != nil {
		return "", fmt.Errorf("resolve user role directory: %w", err)
	}
	return filepath.Join(home, rolesDirName), nil
}

// resolveSeatRole fills a seat that names a role from its role file. The
// project directory .amq/roles beside the declaration wins over the user's
// AMQ home roles directory. fields are the seat entry as written.
func resolveSeatRole(declarationPath string, agent *ProjectAgentConfig, fields map[string]json.RawMessage) error {
	for _, field := range roleSeatFields {
		if _, ok := fields[field]; ok {
			return fmt.Errorf("agent %q names role %q and also sets %q; a seat that names a role sets only handle, role, cwd and named", agent.Handle, agent.Role, field)
		}
	}
	if err := fsq.ValidateHandle(agent.Role); err != nil {
		return fmt.Errorf("agent %q names invalid role %q: a role name is lowercase letters, digits, '_' and '-', and does not start with '-'", agent.Handle, agent.Role)
	}
	fileName := agent.Role + roleFileSuffix
	projectPath := filepath.Join(filepath.Dir(declarationPath), rolesDirName, fileName)
	data, err := readRoleFile(projectPath)
	path := projectPath
	if errors.Is(err, os.ErrNotExist) {
		userDir, dirErr := userRolesDir()
		if dirErr != nil {
			return fmt.Errorf("agent %q role %q not found in %s: %w", agent.Handle, agent.Role, projectPath, dirErr)
		}
		path = filepath.Join(userDir, fileName)
		data, err = readRoleFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("agent %q role %q not found; searched %s and %s", agent.Handle, agent.Role, projectPath, path)
		}
	}
	if err != nil {
		return err
	}
	var role roleFile
	if err := decodeStrictJSON(data, &role); err != nil {
		return fmt.Errorf("role file %s: %w", path, err)
	}
	if role.Schema != RoleSchema {
		return fmt.Errorf("role file %s: unsupported role schema %d", path, role.Schema)
	}
	var roleFields map[string]json.RawMessage
	if err := json.Unmarshal(data, &roleFields); err != nil {
		return fmt.Errorf("role file %s: %w", path, err)
	}
	agent.Command = role.Command
	agent.Adapter = role.Adapter
	agent.Env = role.Env
	agent.ResumePolicy = role.ResumePolicy
	agent.InitialInput = role.InitialInput
	agent.Wrapper = role.Wrapper
	agent.RoleFile = path
	applySeatDefaults(agent, roleFields)
	return nil
}

func readRoleFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read role file %s: %w", path, err)
	}
	return data, err
}

// ListRoles returns each role a seat of the project at projectRoot can name,
// once per name, with the file it resolves to: a project role hides a user
// role of the same name. Files whose name is not a valid role name are not
// roles and are skipped.
func ListRoles(projectRoot string) ([]RoleSource, error) {
	userDir, err := userRolesDir()
	if err != nil {
		return nil, err
	}
	byName := make(map[string]RoleSource)
	for _, scope := range []struct{ name, dir string }{
		{RoleScopeUser, userDir},
		{RoleScopeProject, filepath.Join(projectRoot, ".amq", rolesDirName)},
	} {
		entries, err := os.ReadDir(scope.dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read role directory %s: %w", scope.dir, err)
		}
		for _, entry := range entries {
			name, ok := strings.CutSuffix(entry.Name(), roleFileSuffix)
			if !ok || entry.IsDir() || fsq.ValidateHandle(name) != nil {
				continue
			}
			byName[name] = RoleSource{Name: name, Scope: scope.name, Path: filepath.Join(scope.dir, entry.Name())}
		}
	}
	roles := make([]RoleSource, 0, len(byName))
	for _, role := range byName {
		roles = append(roles, role)
	}
	sort.Slice(roles, func(i, j int) bool { return roles[i].Name < roles[j].Name })
	return roles, nil
}
