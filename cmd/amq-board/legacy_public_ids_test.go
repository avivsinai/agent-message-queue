package main

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func TestTaskSelectionRefusesLegacyNativeAlias(t *testing.T) {
	const namespace = "/fixture/home/.codex"
	const nativeID = "119f0000-0000-4000-8000-000000000001"
	rawAlias := "codex-goals:" + namespace + ":" + nativeID
	sum := sha256.Sum256([]byte("container\x00codex-goals\x00" + namespace))
	legacyAlias := "codex-goals:" + hex.EncodeToString(sum[:6]) + ":" + nativeID
	fact := board.Item{Namespace: namespace, Source: "codex-goals", Ref: board.Ref{Kind: "codex-goal", ID: nativeID}, Title: "Native goal", State: board.StateActive}
	state := board.Snapshot{
		Tasks:   map[string]board.Task{"task-1": {ID: "task-1", Title: "Native goal", Authority: rawAlias, Aliases: []string{rawAlias}, AdmissionAnchors: []string{rawAlias}, Fact: fact}},
		Facts:   map[string]board.AliasFact{rawAlias: {Alias: rawAlias, Fact: fact}},
		Aliases: map[string]string{rawAlias: "task-1"},
	}.WithPublicLabelKey([]byte("0123456789abcdef0123456789abcdef"))
	model := state.Project(board.DefaultConfig(), time.Now(), "test")
	var out strings.Builder
	err := writeSelection(t.Context(), &out, state, model, "", legacyAlias, true)
	if err == nil || err.Error() != "this ID is from an older board version; run amq-board catalogue --json to get the current one" {
		t.Fatalf("legacy alias error = %v", err)
	}
	if len(model.Catalogue) != 1 || len(model.Catalogue[0].Aliases) != 1 {
		t.Fatalf("public catalogue = %+v", model.Catalogue)
	}
	out.Reset()
	if err := writeSelection(t.Context(), &out, state, model, "", model.Catalogue[0].Aliases[0], true); err != nil {
		t.Fatalf("current keyed alias failed: %v", err)
	}
}
