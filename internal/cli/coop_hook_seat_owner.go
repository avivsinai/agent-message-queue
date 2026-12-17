package cli

import "github.com/avivsinai/agent-message-queue/internal/launch"

const envSeatHostOwner = "AMQ_SEAT_HOST_OWNER"

type seatHostOwner struct {
	Root   string                `json:"root"`
	Handle string                `json:"handle"`
	Holder launch.HolderIdentity `json:"holder"`
}
