package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/dispatch"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// loadDispatchWIP reads the project's opt-in work limits. A bad setting, or no
// fresh facts from the board, never stops dispatch: it warns with the reason
// and returns nil, which keeps the rule of a project without the setting.
func loadDispatchWIP(rc amqrcResult, auth outgoingMessage) (*dispatch.WIP, error) {
	profile, err := boardcontract.ParseWIPProfile(rc.DispatchWIPProfile())
	if err != nil {
		return nil, writeStderr("warning: %s; the setting is ignored.\n", sanitizeForTTY(err.Error()))
	}
	if profile == nil {
		return nil, nil
	}
	facts, err := readWIPFacts(auth)
	if err == nil {
		err = facts.CheckFresh(time.Now())
	}
	if err != nil {
		return nil, writeStderr("warning: dispatch.wip_profile %s has no effect now: %s; run amq-board sync.\n", profile.Name, sanitizeForTTY(err.Error()))
	}
	return &dispatch.WIP{Profile: *profile, Facts: facts}, nil
}

func readWIPFacts(auth outgoingMessage) (boardcontract.WIPFacts, error) {
	var facts boardcontract.WIPFacts
	authority, release, err := dispatchConfigAuthority(auth)
	if err != nil {
		return facts, err
	}
	defer release()
	raw, err := authority.ReadRegularNoFollow(boardcontract.WIPFactsPath)
	if errors.Is(err, os.ErrNotExist) {
		return facts, errors.New("the board has not published its facts")
	}
	if err != nil {
		return facts, err
	}
	if err := json.Unmarshal(raw, &facts); err != nil {
		return facts, fmt.Errorf("the board facts are unreadable: %w", err)
	}
	return facts, nil
}

// dispatchConfigAuthority opens the base root that holds shared state for the
// delivery queue. The caller must call release.
func dispatchConfigAuthority(auth outgoingMessage) (authority *fsq.DeliveryRoot, release func(), err error) {
	pin, err := loadSessionPin()
	if err != nil {
		return nil, nil, err
	}
	base, id := localMailboxConfigAuthority(auth.deliveryRoot, pin, false)
	if base == "" || base == auth.deliveryFS.Base() {
		return auth.deliveryFS, func() {}, nil
	}
	authority, err = openConfigAuthority(base, id)
	if err != nil {
		return nil, nil, err
	}
	return authority, func() { _ = authority.Close() }, nil
}
