package permlearn

// SHORTCUT: local consent writer gate; enable only after board and terminal
// proof readers are deployed and the owner chooses terminal confirmation.
const localConsentWriterEnabled = false

// LocalAutoAllowConsentEnabled reports whether board and terminal writers may
// emit their released proof shape and change Claude settings.
func LocalAutoAllowConsentEnabled() bool { return localConsentWriterEnabled }
