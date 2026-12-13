package roster

import (
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/config"
)

func TestCheckSendRequiresEveryApplicableRoster(t *testing.T) {
	declarations := Declarations{
		{SendPeers: config.SendPeers{"consultant": {"lead"}}},
		{SendPeers: config.SendPeers{"consultant": {"other"}}},
	}
	restricted, err := declarations.CheckSend("lead", "consultant")
	if !restricted || err == nil {
		t.Fatalf("second roster widened the first: restricted=%v err=%v", restricted, err)
	}
}

func TestParseChecksPeersWhenAgentsAreInvalid(t *testing.T) {
	t.Run("valid restriction", func(t *testing.T) {
		roster := parse("config.json", []byte(`{"agents":"alpha","send_peers":{"consultant":["lead"]}}`), nil)
		if roster.Err == nil || roster.SendPeersErr != nil {
			t.Fatalf("parse errors = roster %v, peers %v", roster.Err, roster.SendPeersErr)
		}
		restricted, err := (Declarations{roster}).CheckSend("coder", "consultant")
		if !restricted || err == nil {
			t.Fatalf("invalid agents bypassed peers: restricted=%v err=%v", restricted, err)
		}
	})
	t.Run("partial agents", func(t *testing.T) {
		roster := parse("config.json", []byte(`{"agents":["alpha",1,"beta"]}`), nil)
		if roster.Err == nil || len(roster.Agents) != 0 {
			t.Fatalf("partial agents escaped the legacy error: agents=%+v err=%v", roster.Agents, roster.Err)
		}
	})
	t.Run("invalid restriction", func(t *testing.T) {
		roster := parse("config.json", []byte(`{"agents":"alpha","send_peers":{"consultant":[]}}`), nil)
		if roster.Err == nil || roster.SendPeersErr == nil {
			t.Fatalf("parse errors = roster %v, peers %v", roster.Err, roster.SendPeersErr)
		}
	})
}

func TestParseKeepsPeerRuleErrorsSeparateFromRosterErrors(t *testing.T) {
	roster := parse("config.json", []byte(`{"agents":["alpha"],"send_peers":{"beta":[]}}`), nil)
	if roster.Err != nil || roster.SendPeersErr == nil {
		t.Fatalf("parse errors = roster %v, peers %v", roster.Err, roster.SendPeersErr)
	}
	if len(roster.Agents) != 1 || roster.Agents[0] != "alpha" {
		t.Fatalf("valid agents were lost: %+v", roster.Agents)
	}
}
