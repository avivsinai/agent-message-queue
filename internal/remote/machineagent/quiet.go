package machineagent

// Busy reports only live turn, queued-turn or decision-worker activity.
// Completed hand-offs and outbox records are durable elsewhere and do not
// hold a refresh. Turn and owner locks are taken separately.
func (s *Agent) Busy() (busy bool, what string) {
	s.mu.Lock()
	turn := false
	for _, session := range s.sessions {
		if session.turn != nil {
			turn = true
			break
		}
	}
	s.mu.Unlock()
	if turn {
		return true, "a turn in progress"
	}
	return s.owners.Busy()
}

// Busy reports queued owner work and active decision callbacks. A nil queue
// and a completed worker are not live work.
func (o *ownerTurns) Busy() (busy bool, what string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.decisionWorkers != 0 {
		return true, "an owner decision in progress"
	}
	if len(o.queues) != 0 {
		return true, "owner turns waiting for a response"
	}
	return false, ""
}
