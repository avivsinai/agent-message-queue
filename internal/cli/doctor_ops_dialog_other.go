//go:build !darwin && !linux

package cli

import "time"

// The dialog facts of doctor --ops come from the agent's wake directory, a
// Unix-only surface (openat, the marker lock). Builds without it carry no
// dialog object: the JSON field stays absent and the text row says nothing.

// opsAgentDialog is the per-agent dialog object of doctor --ops --json; see
// doctor_ops_dialog_unix.go for the real one.
type opsAgentDialog struct {
	State      string   `json:"state"`
	OpenedAt   string   `json:"opened_at,omitempty"`
	AgeSeconds *float64 `json:"age_seconds,omitempty"`
	Harness    string   `json:"harness,omitempty"`
	What       string   `json:"what,omitempty"`
}

// opsAgentDialogFor reports no dialog state on a build that cannot read the
// wake directory.
func opsAgentDialogFor(_ *opsAgent, _, _ string, _ time.Time) *opsAgentDialog {
	return nil
}

// dialogRowNote is the dialog part of an agent's ops text row; empty here.
func dialogRowNote(_ opsAgent, _ time.Time) string {
	return ""
}
