package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/launchapi"
)

func teamNewBrowserPageFunction(t *testing.T, source, name, next string) string {
	t.Helper()
	start := strings.Index(source, "    function "+name)
	end := strings.Index(source, "    "+next)
	if start < 0 || end <= start {
		t.Fatalf("browser function %s is missing", name)
	}
	return source[start:end]
}

// Review finding: New team form review found that a hand-copied Preview fixture accepted values the producer cannot write and could not detect renamed display keys.
func TestTeamNewBrowserPreviewRendersProducerFacts(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to exercise the producer Preview")
	}
	fixture, _, request := newTeamNewBrowserFixture(t)
	authority := &teamNewBrowserAuthority{prepareDetailed: func(ctx context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
		prepared, details, err := prepareTeamNewBrowserHTTP(ctx, request)
		prepared.Reason = "Review exact provider facts."
		for i := range prepared.Preview.Participants {
			prepared.Preview.Participants[i].Command.EnvOverlay = map[string]string{"AMQ_SEAT_STATUS": "active", "AMQ_SESSION": "fixture"}
		}
		return prepared, details, err
	}}
	actionID, err := newBoardActionID(fixture.env.Now())
	if err != nil {
		t.Fatal(err)
	}
	preview, _, err := authority.buildPreview(t.Context(), fixture.store, fixture.env, fixture.state, request, actionID, fixture.env.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !preview.PasskeyRequired || len(preview.Seats) < 2 {
		t.Fatalf("producer Preview = %+v", preview)
	}
	expected := []string{preview.Outcome, preview.Reason, preview.TrustQuestion}
	for _, seat := range preview.Seats {
		if len(seat.EnvOverlayKeys) == 0 || seat.ExecutableIdentity == "" || len(seat.Argv) == 0 {
			t.Fatalf("producer seat facts = %+v", seat)
		}
		expected = append(expected, strings.Join(seat.Argv, " "), seat.ExecutableIdentity, strings.Join(seat.EnvOverlayKeys, ", "))
	}
	rawPreview, err := json.Marshal(preview)
	if err != nil {
		t.Fatal(err)
	}
	rawExpected, err := json.Marshal(expected)
	if err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile("../../internal/board/web/page.js")
	if err != nil {
		t.Fatal(err)
	}
	program := teamNewBrowserPageFunction(t, string(page), "signature", "function issue") +
		teamNewBrowserPageFunction(t, string(page), "previewText", "function showPrepared") +
		teamNewBrowserPageFunction(t, string(page), "showPrepared", "function receiveTeam") +
		teamNewBrowserPageFunction(t, string(page), "saveAttempt", "function clearAttempt") + `
function node() { return {children:[],hidden:true,textContent:"",replaceChildren:function(){this.children=[];},appendChild:function(child){this.children.push(child);}}; }
function text(node) { return node.textContent+"\n"+node.children.map(text).join("\n"); }
var nodes={},store={working:null,attempts:[]},prepared=null;
var page={querySelector:function(selector){if(!nodes[selector])nodes[selector]=node();return nodes[selector];}};
var document={createElement:function(){return node();}};
function readStore(){return store;}
function writeStore(working,attempts){store={working:working,attempts:attempts};}
function draft(){return value;}
var serverPreview=` + string(rawPreview) + `;
var value=JSON.parse(serverPreview.request);
if(!showPrepared(value,{action_id:serverPreview.action_id,payload:serverPreview}))throw new Error("producer Preview was rejected");
var shown=Object.values(nodes).map(text).join("\n");
for(const expected of ` + string(rawExpected) + `){
  if(!shown.includes(expected))throw new Error("producer fact missing: "+expected+" in "+shown);
}
if(store.attempts.length!==1||"preview" in store.attempts[0]||JSON.stringify(store).includes(serverPreview.project_root)){
  throw new Error("prepared paths entered draft storage: "+JSON.stringify(store));
}
`
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "-")
	cmd.Stdin = strings.NewReader(program)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("producer Preview rendering: %v\n%s\nProgram: %s", err, output, strconv.Quote(program))
	}
}
