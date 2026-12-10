package core

// NativePromptLocatorValid reports whether the report names the exact current
// attachment and native session of that attachment, not merely the same handle.
func (e *Endpoint) NativePromptLocatorValid(req PromptReport) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	h := e.promptHandoverLocked(req.TargetID)
	if h == nil || req.Instance == "" || h.PromptInstance() != req.Instance {
		return false
	}
	n, ok := h.(NativeIdentifier)
	return ok && req.Prompt.NativeSession != "" && n.NativeSessionID() == req.Prompt.NativeSession
}
