package launch

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

type Wrapper struct {
	Executable string   `json:"executable"`
	Args       []string `json:"args,omitempty"`
}

const (
	WrapperProjectContainedCode  = "wrapper_project_contained"
	ProviderProjectContainedCode = "provider_project_contained"
	AMQProjectContainedCode      = "amq_launcher_project_contained"
)

type LaunchPathError struct {
	Code string
	Path string
}

func (e *LaunchPathError) Error() string {
	field := "executable"
	switch e.Code {
	case ProviderProjectContainedCode:
		field = "provider executable"
	case WrapperProjectContainedCode:
		field = "wrapper executable"
	case AMQProjectContainedCode:
		field = "AMQ launcher executable"
	}
	return fmt.Sprintf("%s: %s resolves inside the project", e.Code, field)
}

type launchRefusalError struct {
	text  string
	cause error
}

func (e *launchRefusalError) Error() string { return e.text }
func (e *launchRefusalError) Unwrap() error { return e.cause }

func wrapperError(reason string, cause error) error {
	return &launchRefusalError{text: "wrapper executable: " + reason, cause: cause}
}

func wrapperOSError(reason string, err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		reason = "not found"
	case errors.Is(err, fs.ErrPermission):
		reason = "no permission to read"
	}
	return wrapperError(reason, err)
}

func (wrapper Wrapper) Validate() error {
	if !utf8.ValidString(wrapper.Executable) || strings.ContainsRune(wrapper.Executable, 0) {
		return fmt.Errorf("executable must be valid UTF-8 without NUL")
	}
	if !filepath.IsAbs(wrapper.Executable) || filepath.Clean(wrapper.Executable) != wrapper.Executable {
		return fmt.Errorf("executable must be a clean absolute path")
	}
	for i, arg := range wrapper.Args {
		if arg == "" {
			return fmt.Errorf("args[%d] must not be empty", i)
		}
		if !utf8.ValidString(arg) || strings.ContainsRune(arg, 0) {
			return fmt.Errorf("args[%d] must be valid UTF-8 without NUL", i)
		}
	}
	return nil
}

func validateWrapperFile(wrapper *Wrapper) error {
	if wrapper == nil {
		return nil
	}
	if err := wrapper.Validate(); err != nil {
		return err
	}
	info, err := os.Stat(wrapper.Executable)
	if err != nil {
		return wrapperOSError("could not be read", err)
	}
	if !info.Mode().IsRegular() {
		return wrapperError("not a regular file", nil)
	}
	if err := validateWrapperExecutable(wrapper.Executable, info.Mode()); err != nil {
		return err
	}
	return nil
}

func validateWrapperFileForProject(wrapper *Wrapper, projectRoot string) error {
	if err := validateWrapperFile(wrapper); err != nil {
		return err
	}
	if wrapper == nil {
		return nil
	}
	resolved, err := filepath.EvalSymlinks(wrapper.Executable)
	if err != nil {
		return wrapperOSError("could not be resolved", err)
	}
	return rejectProjectContained(projectRoot, wrapper.Executable, resolved, WrapperProjectContainedCode)
}

func cloneWrapper(wrapper *Wrapper) *Wrapper {
	if wrapper == nil {
		return nil
	}
	return &Wrapper{Executable: wrapper.Executable, Args: slices.Clone(wrapper.Args)}
}

func applyWrapper(plan AgentPlan, wrapper *Wrapper) (AgentPlan, error) {
	if wrapper == nil {
		return plan, nil
	}
	if err := validateWrapperFile(wrapper); err != nil {
		return AgentPlan{}, err
	}
	offset := len(wrapper.Args) + 1
	argv := make([]string, 0, offset+len(plan.Argv))
	argv = append(argv, wrapper.Executable)
	argv = append(argv, wrapper.Args...)
	argv = append(argv, plan.Argv...)
	plan.Argv = argv
	for i := range plan.DynamicArgv {
		plan.DynamicArgv[i].Index += offset
	}
	if plan.InitialInput != nil {
		plan.InitialInput.ArgvIndex += offset
	}
	plan.Wrapper = cloneWrapper(wrapper)
	return plan, plan.Validate()
}

func providerExecutable(plan AgentPlan) (string, error) {
	index := 0
	if plan.Wrapper != nil {
		index = len(plan.Wrapper.Args) + 1
	}
	if index >= len(plan.Argv) || strings.TrimSpace(plan.Argv[index]) == "" {
		return "", fmt.Errorf("provider executable is missing from wrapped argv")
	}
	return plan.Argv[index], nil
}
