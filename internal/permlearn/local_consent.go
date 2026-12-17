package permlearn

// SHORTCUT: board consent writer gate; open one release after its reader ships.
// Terminal remains Block-only by owner policy and has no writer gate.
const boardConsentWriterEnabled = false

// BoardAutoAllowConsentEnabled reports whether the board may offer its passkey
// write control and emit board-bound write proof.
func BoardAutoAllowConsentEnabled() bool { return boardConsentWriterEnabled }
