package board

import (
	"strings"
	"testing"
	"time"
)

func TestOwnerSendPageOnlyBaseSeatForms(t *testing.T) {
	model := Model{BaseRoot: "/authenticated/base", GeneratedAt: time.Now(), PublishedAt: time.Now(), Stations: []Station{{Handle: "worker"}, {Session: "source", Handle: "worker"}}}
	floor := buildFloorPage(model, model.GeneratedAt)
	if len(floor.Sessions) != 2 || !floor.Sessions[0].Stations[0].OwnerSend || floor.Sessions[1].Stations[0].OwnerSend {
		t.Fatalf("computed owner-send eligibility: %+v", floor.Sessions)
	}
	var live strings.Builder
	if err := writeLiveHTML(&live, model, "fixture-authority", ""); err != nil {
		t.Fatal(err)
	}
	page := live.String()
	if strings.Count(page, "<form data-owner-send-form") != 1 {
		t.Fatal("base seat did not get the only live form")
	}
	for _, want := range []string{`data-session=""`, `data-handle="worker"`, `data-command="amq send --root /authenticated/base --me user --to worker --body -"`} {
		if !strings.Contains(page, want) {
			t.Errorf("live page lacks %q", want)
		}
	}
	var unauthenticated strings.Builder
	if err := WriteLiveHTML(&unauthenticated, model); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(unauthenticated.String(), "<form data-owner-send-form") {
		t.Fatal("page without write authority rendered a send form")
	}
	var static strings.Builder
	if err := WriteHTML(&static, model, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(static.String(), "<form data-owner-send-form") || !strings.Contains(static.String(), "amq send --root /authenticated/base --me user --to worker --body -") {
		t.Fatal("static page lost its copy fallback or gained live authority")
	}
}
