package cli

import (
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/passkey"
)

func newResumeGrantVerifier(root *fsq.DeliveryRoot) (launch.ResumeGrantVerifier, error) {
	base := filepath.Dir(root.Base())
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		return nil, err
	}
	keys, err := passkey.OwnerFile()
	if err != nil {
		return nil, err
	}
	return boardcontract.NewResumeGrantVerifier(base, identity, keys.HostKeys), nil
}
