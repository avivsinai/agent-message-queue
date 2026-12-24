// Package zapmoved answers one question for the other contexts: did a finished
// host move bring this root to this host? The transfer journal stays private
// to the host move.
package zapmoved

import "github.com/avivsinai/agent-message-queue/internal/zaptx"

// DestinationOwns reports whether a finished move gave this root its open
// gate. It never writes. A root that no move brought here, or whose move is
// pending, is false. Unreadable or competing transfer evidence is an error,
// never proof of a move.
func DestinationOwns(root string) (bool, error) {
	return zaptx.DestinationOwns(root)
}
