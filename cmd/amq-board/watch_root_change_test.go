package main

import (
	"github.com/avivsinai/agent-message-queue/internal/board"
	"sync/atomic"
	"testing"
)

func TestCompletePassAfterIdentityChangeReopensWatch(t *testing.T) {
	t.Parallel()
	var opened atomic.Int32
	s, state := newWatchFixture(t, &opened)
	id := "root-A"
	s.root = func() (boardContext, error) {
		return boardContext{BaseRoot: state.BaseRoot, Root: state.BaseRoot, RootID: id, BaseRootID: id}, nil
	}
	state.BaseRootID = id
	state.Input.Results = []board.NamedResult{{Name: "amq", Result: board.Result{AMQ: &board.AMQContext{Sessions: []board.SessionInfo{{Path: state.BaseRoot}}}}}}
	if err := s.rebuild(state); err != nil {
		t.Fatal(err)
	}
	original := s.watcher
	id = "root-B"
	state.BaseRootID = id
	if err := s.rebuild(state); err != nil {
		return
	}
	if original == s.watcher {
		t.Fatal("old watcher reused and relabelled for root B")
	}
}

func TestCompletePassRefusesSnapshotRootIdentityDisagreement(t *testing.T) {
	t.Parallel()
	s, state := newWatchFixture(t, nil)
	state.BaseRootID = "snapshot-root"
	s.root = func() (boardContext, error) {
		return boardContext{BaseRoot: state.BaseRoot, Root: state.BaseRoot, RootID: "pinned-root", BaseRootID: "pinned-root"}, nil
	}
	state.Input.Results = []board.NamedResult{{Name: "amq", Result: board.Result{AMQ: &board.AMQContext{Sessions: []board.SessionInfo{{Path: state.BaseRoot}}}}}}
	if err := s.rebuild(state); err == nil {
		t.Fatal("snapshot/root identity disagreement accepted")
	}
	if s.watcher != nil || s.validated != nil {
		t.Fatal("identity disagreement recorded a trusted watch")
	}
}
