package instruction

// RelayContext is reserved for an owner relay: the words of a promoted owner
// record that a seat passes on to a seat in another session. No command writes
// or checks a relay yet. Every entry point that takes a caller's context
// refuses this key, so an ordinary message cannot carry it.
const RelayContext = "owner_relay"
