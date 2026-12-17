package permlearn

// SHORTCUT: board consent writer gate; open only after the first release
// containing the #2670 reader, and only with or after the phone gate, which
// publishes rule-bearing questions and registers forget. v0.280.0 refuses
// board KindWrite. Terminal remains Block-only and has no writer gate.
const boardConsentWriterEnabled = false

// BoardAutoAllowConsentEnabled reports whether the board may offer its passkey
// write control and emit board-bound write proof.
func BoardAutoAllowConsentEnabled() bool { return boardConsentWriterEnabled }
