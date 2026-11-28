package board

import "testing"

func TestAtkC(t *testing.T) {
	m := Model{}
	buildInbox(&m, nil, nil, nil, DefaultConfig())
	t.Logf("nil SeenTasks ok items=%d", len(m.Inbox.Items))
}
