package board

import (
	"encoding/json"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

func newTeamJSFunction(t *testing.T, source, name, next string) string {
	t.Helper()
	start := strings.Index(source, "    function "+name+"(")
	if start < 0 {
		t.Fatalf("New team function %s is missing", name)
	}
	end := strings.Index(source[start:], next)
	if end < 0 {
		t.Fatalf("New team function %s has no matching boundary", name)
	}
	return source[start : start+end]
}

func TestNewTeamReceivesRealActionOutcomes(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to exercise the New team response handler")
	}
	page, err := os.ReadFile("web/page.js")
	if err != nil {
		t.Fatal(err)
	}
	source := string(page)
	blocks := newTeamJSFunction(t, source, "markUncertain", "    function renderChoices") +
		newTeamJSFunction(t, source, "receiveTeam", "    async function chooseDecision") +
		newTeamJSFunction(t, source, "update", "    page.addEventListener(\"input\"")
	actionID := "A-01234567-fedcba098765"
	cases := []struct {
		Name   string
		Status int
		Answer AnswerResult
		Want   string
	}{
		{Name: "confirmed controller success", Status: 200, Want: "success", Answer: AnswerResult{
			ActionID: actionID, Recipient: "example-team-lead", ID: "real-controller-message", Thread: "p2p/example-team-lead__user",
		}},
		{Name: "real native choice", Status: 409, Want: "choice", Answer: AnswerResult{
			ActionID: actionID, Session: "example-team", Choices: []TeamCreateChoice{{
				ActionID: "sha256:2222222222222222222222222222222222222222222222222222222222222222",
				Kind:     "unsupported_capability_ack", ReasonCode: "provider_capability_missing",
				AllowedDecisions: []string{"accept_degraded", "abort"},
			}},
		}},
		{Name: "unknown dispatch outcome", Status: 502, Want: "uncertain", Answer: AnswerResult{
			ActionID: actionID, Indeterminate: true, Reason: "Mission result unknown",
			CheckThread: "amq thread --root /scratch/example-team --id p2p/user__example-team-lead",
		}},
		{Name: "anonymous authority refusal", Status: 403, Want: "refusal", Answer: AnswerResult{Reason: "write authority refused"}},
	}
	raw, err := json.Marshal(cases)
	if err != nil {
		t.Fatal(err)
	}
	program := `
const actionID = ` + strconv.Quote(actionID) + `;
const cases = ` + string(raw) + `;
var pending=false,pendingChoice=null,live=true;
var savedUncertain=false,lastText="",lastError=false,presented=null;
var nameField={value:"original"},missionField={value:"original"},repoField={value:"example"};
var start={disabled:false,hidden:false,title:""},page={dataset:{writeToken:"fixture-writer"}};
var missionCount={textContent:""},config={mission_max_characters:4000};
function renderChoices() {}
function repository() { return {default_coders:[]}; }
function renderRows() {}
function draft() { return {name:"example-team",repository:"example",mission:"Mission",coders:[]}; }
function issue() { return ""; }
function attempt() { return {id:actionID,uncertain:savedUncertain}; }
function saveAttempt(value,id,uncertain) { savedUncertain=uncertain; }
function readStore() { return {attempts:[]}; }
function writeStore() {}
function showResult(text,error) { lastText=text;lastError=error; }
function presentChoices(value,id,choices) {
  if (!Array.isArray(choices) || choices.length === 0 || !choices[0].action_id) return false;
  pendingChoice=choices;presented=choices;return true;
}
` + "\n" + blocks + `
for (const item of cases) {
  savedUncertain=false;lastText="";lastError=false;presented=null;pendingChoice=null;pending=false;
  nameField.value="original";missionField.value="original";
  receiveTeam({name:"example-team"},actionID,{ok:item.Status>=200 && item.Status<300,status:item.Status,reply:item.Answer});
  update(false);
  const actual=JSON.stringify({savedUncertain,lastText,lastError,presented,disabled:start.disabled,hidden:start.hidden});
  if (item.Want === "success") {
    if (savedUncertain || start.disabled || start.hidden || lastError || !lastText.includes(item.Answer.id)) throw new Error(item.Name+": success was not accepted: "+actual);
  } else if (item.Want === "choice") {
    if (!presented || !start.hidden || !start.disabled || savedUncertain || lastError) throw new Error(item.Name+": native choices were not presented: "+actual);
  } else if (item.Want === "uncertain") {
    if (presented || !savedUncertain || !start.disabled || !lastError || !lastText.includes(item.Answer.reason)) throw new Error(item.Name+": uncertainty was not preserved: "+actual);
  } else {
    if (presented || savedUncertain || start.disabled || !lastError || !lastText.includes(item.Answer.reason)) throw new Error(item.Name+": anonymous refusal disabled Start: "+actual);
  }
}
`
	harness := `
const vm = require("vm");
const context = {TextEncoder,Date,console};
context.globalThis=context;
vm.createContext(context);
` + "vm.runInContext(" + strconv.Quote(program) + ", context);"
	cmd := exec.Command(node, "-e", harness)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("New team response handling: %v\n%s", err, output)
	}
}
