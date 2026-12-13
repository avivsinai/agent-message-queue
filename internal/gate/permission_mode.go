package gate

// PermissionModeAsks reports whether Claude can show an actual owner
// permission dialog. dontAsk auto-denies prompts and is not owner evidence.
func PermissionModeAsks(mode string) bool {
	return mode == "default" || mode == "acceptEdits"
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
