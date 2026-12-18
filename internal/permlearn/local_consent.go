package permlearn

// SHORTCUT: board consent writer gate; remove when the passkey writer ships.
const localConsentWriterEnabled = false

// LocalAutoAllowConsentEnabled reports whether the board writer may emit its
// released proof shape and change Claude settings. Terminal decisions are
// always Block-only and do not consult this gate.
func LocalAutoAllowConsentEnabled() bool { return localConsentWriterEnabled }
