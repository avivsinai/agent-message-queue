package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"slices"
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

// PR #2816 review: a hand-copied Preview fixture accepted values the producer
// cannot write and could not detect renamed display keys or missing authority.
func TestTeamNewBrowserPreviewRendersProducerFacts(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to exercise the producer Preview")
	}
	fixture, _, request := newTeamNewBrowserFixture(t)
	authority := &teamNewBrowserAuthority{prepareDetailed: func(ctx context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
		for i := range request.Intent.Participants {
			request.Intent.Participants[i].EnvOverlay = map[string]string{"AMQ_SEAT_STATUS": "1"}
		}
		request.Intent.Participants[0].Args = append(request.Intent.Participants[0].Args, "--dangerously-skip-permissions")
		return launchapi.PrepareDetailed(ctx, request)
	}}
	actionID, err := newBoardActionID(fixture.env.Now())
	if err != nil {
		t.Fatal(err)
	}
	preview, created, err := authority.buildPreview(t.Context(), fixture.store, fixture.env, fixture.state, request, actionID, fixture.env.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(preview.Authority, created.Prepared.Preview.Authority) {
		t.Fatalf("browser authority = %q, CLI authority = %q", preview.Authority, created.Prepared.Preview.Authority)
	}
	if !preview.PasskeyRequired || len(preview.Seats) < 2 {
		t.Fatalf("producer Preview = %+v", preview)
	}
	expected := []string{strings.Join([]string{preview.ProjectRoot, preview.Launcher, preview.Outcome}, " · "), preview.TrustQuestion}
	if preview.Reason != "" {
		expected = append(expected, preview.Reason)
	}
	if len(preview.Authority) == 0 {
		t.Fatal("producer Preview has no authority facts")
	}
	expected = append(expected, "Authority:")
	for _, line := range preview.Authority {
		expected = append(expected, "  "+line)
	}
	if len(preview.Seats[0].BypassArgs) == 0 {
		t.Fatalf("producer Preview has no approval bypass: %+v", preview.Seats[0])
	}
	for _, seat := range preview.Seats {
		if len(seat.EnvOverlayKeys) == 0 || seat.ExecutableIdentity == "" || len(seat.Argv) == 0 {
			t.Fatalf("producer seat facts = %+v", seat)
		}
		expected = append(expected,
			strings.Join([]string{seat.Type, seat.Handle, seat.Harness, seat.Model}, " · "),
			strings.Join(seat.Argv, " "), "Executable identity: "+seat.ExecutableIdentity)
		optional := []struct {
			value  string
			prefix string
		}{
			{seat.Cwd, "Working directory: "},
			{seat.Worktree, "Worktree: "},
			{seat.Wrapper, "Wrapper: "},
			{seat.WrapperIdentity, "Wrapper identity: "},
			{seat.ApprovalReviewer, "Approvals reviewer: "},
			{seat.TerminalOnlyReason, "Terminal only: "},
		}
		for _, fact := range optional {
			if fact.value != "" {
				expected = append(expected, fact.prefix+fact.value)
			}
		}
		if len(seat.EnvOverlayKeys) != 0 {
			expected = append(expected, "Environment keys: "+strings.Join(seat.EnvOverlayKeys, ", "))
		}
		if len(seat.BypassArgs) != 0 {
			expected = append(expected, "Approval bypass: "+strings.Join(seat.BypassArgs, " "))
		}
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
if(nodes["[data-new-team-preview]"].hidden)throw new Error("producer Preview panel is hidden");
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
