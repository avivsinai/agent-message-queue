package gate

// PermissionModeAsks reports whether Claude puts a hook's ask to the owner.
// In auto mode the ask goes to the permission prompt, not to the classifier.
// Plan mode is absent because a planning command can run with no prompt, and
// dontAsk auto-denies prompts and is not owner evidence.
func PermissionModeAsks(mode string) bool {
	return mode == "default" || mode == "acceptEdits" || mode == "auto"
}

// PermissionModeExternal reports modes with no Claude permission prompt where
// a signed external owner decision can govern a later exact retry.
func PermissionModeExternal(mode string) bool {
	return mode == "bypassPermissions" || mode == "dontAsk"
}

// CanonicalPermissionMode bounds harness mode metadata for audit state.
// Missing and future modes fail closed instead of becoming terminal evidence.
func CanonicalPermissionMode(mode string) string {
	switch mode {
	case "":
		return "missing"
	case "missing", "unknown":
		return mode
	case "default", "acceptEdits", "dontAsk", "bypassPermissions", "plan", "auto", "manual":
		return mode
	default:
		return "unknown"
	}
}

// ValidPermissionMode accepts the bounded audit representation. Empty is the
// legacy representation from before permission modes were recorded.
func ValidPermissionMode(mode string) bool {
	if mode == "" {
		return true
	}
	return CanonicalPermissionMode(mode) == mode
}
