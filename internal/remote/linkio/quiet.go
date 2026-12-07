package linkio

import "time"

// Busy reports live link activity, not durable offers, owned outcomes or
// ledger/spool records. Its own lock is never held while reading another
// owner. Dispatcher jobs and held tasks retain their existing lock domains.
func (c *Carrier) Busy() (busy bool, what string) {
	c.mu.Lock()
	writing := c.writing != 0
	waiting := len(c.waiters) != 0
	retiring := len(c.retiringGrants) != 0
	removing := len(c.revokes) != 0
	retired := len(c.retired) != 0
	sess := c.sess
	legacyGrants := c.revokedBindings.Load()
	unwritten := legacyGrants != nil && len(*legacyGrants) != 0
	c.mu.Unlock()
	switch {
	case waiting:
		return true, "a link call waiting for its response"
	case removing:
		return true, "a consent removal that is not yet written"
	case retiring:
		return true, "a grant or consent revocation awaiting its durable decision"
	case unwritten:
		return true, "a grant revocation awaiting its replacement generation"
	case retired:
		return true, "a request from a retired connection still running"
	case writing:
		return true, "a write in progress"
	}
	if sess != nil && sess.dispatch != nil {
		sess.dispatch.mu.Lock()
		hasJobs := sess.dispatch.queued != 0
		sess.dispatch.mu.Unlock()
		if hasJobs {
			return true, "a link request queued or running"
		}
	}
	c.namedMu.Lock()
	pendingGrant := c.named.Load()
	revoking := false
	if pendingGrant != nil {
		for _, hold := range *pendingGrant {
			if hold.unsettled || hold.awaitingReplay {
				revoking = true
				break
			}
		}
	}
	c.namedMu.Unlock()
	if revoking {
		return true, "a grant revocation awaiting its durable decision"
	}
	nowFn := c.cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()
	held := false
	c.held.mu.Lock()
	for _, task := range c.held.tasks {
		if now.Before(task.NotAfter) {
			held = true
			break
		}
	}
	c.held.mu.Unlock()
	if held {
		return true, "a held task waiting for the user's confirmation"
	}
	return false, ""
}
