package dialogguard

// HookNotice reports a missing or stale dialog hook without changing it.
type HookNotice struct {
	Harness  string `json:"harness"`
	Settings string `json:"settings"`
	Message  string `json:"message"`
}
