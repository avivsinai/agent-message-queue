package launch

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

type PrepareExecutionOptionsPresence struct {
	Injector bool
}

// ValidatePrepareExecutionOptionsGrammar is the single input-grammar validator
// for public launch intents and the managed execution-options codec.
func ValidatePrepareExecutionOptionsGrammar(options PrepareExecutionOptions, presence PrepareExecutionOptionsPresence) error {
	injectorConfigured := presence.Injector || options.InjectorMode != "" || options.InjectorVia != "" || len(options.InjectorArgs) != 0

	switch options.WakeMode {
	case "disabled":
		if strings.TrimSpace(options.AuditReason) == "" {
			return fmt.Errorf("disabled wake requires an audit reason")
		}
		if options.RequireWake {
			return fmt.Errorf("require_wake conflicts with disabled wake")
		}
		if injectorConfigured {
			return fmt.Errorf("disabled wake forbids injector settings")
		}
	case "enabled":
		if options.AuditReason != "" {
			return fmt.Errorf("enabled wake forbids a disabled-wake audit reason")
		}
	default:
		return fmt.Errorf("invalid wake mode %q", options.WakeMode)
	}

	if injectorConfigured {
		if !slices.Contains([]string{"auto", "raw", "paste", "none", "claude-native"}, options.InjectorMode) {
			return fmt.Errorf("invalid injector mode %q", options.InjectorMode)
		}
		if options.InjectorMode == "none" && (options.InjectorVia != "" || len(options.InjectorArgs) != 0) {
			return fmt.Errorf("injector mode none forbids via and args")
		}
		if options.InjectorMode == "claude-native" && (options.InjectorVia != "" || len(options.InjectorArgs) != 0) {
			return fmt.Errorf("injector mode claude-native forbids via and args")
		}
		if options.InjectorMode == "claude-native" && !options.RequireWake {
			return fmt.Errorf("injector mode claude-native requires require_wake")
		}
		if options.InjectorVia != "" {
			if !filepath.IsAbs(options.InjectorVia) || filepath.Clean(options.InjectorVia) != options.InjectorVia || strings.ContainsRune(options.InjectorVia, 0) {
				return fmt.Errorf("injector via must be a clean absolute path")
			}
		} else if len(options.InjectorArgs) != 0 {
			return fmt.Errorf("injector args require via")
		}
		for _, arg := range options.InjectorArgs {
			if !utf8.ValidString(arg) || strings.ContainsRune(arg, 0) {
				return fmt.Errorf("injector args contain an invalid value")
			}
		}
	}
	return nil
}
