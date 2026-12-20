package board

import (
	"encoding/json"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/launchapi"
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

func TestNewTeamDraftPreservesMissionVerbatim(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to exercise the New team draft")
	}
	config, err := json.Marshal(newTeam(newTeamTestRepositories(), nil))
	if err != nil {
		t.Fatal(err)
	}
	program := `
var nameField={value:"example-team"},repoField={value:"example"},missionField={value:"    preserve indentation\n"};
function aliases() { return []; }
var config=` + string(config) + `;
config.reserved_name_error=function(name) { return "team name "+JSON.stringify(name)+" is reserved"; };
function repository() { return {models:[]}; }
` + newTeamJSFunction(t, pageJS, "draft", "    function signature") +
		newTeamJSFunction(t, pageJS, "signature", "    function issue") +
		newTeamJSFunction(t, pageJS, "issue", "    function attempt") + `
var value=draft();
if (value.mission !== "    preserve indentation\n") throw new Error("draft changed Mission bytes: "+JSON.stringify(value));
var trimmed=Object.assign({},value,{mission:"preserve indentation"});
if (signature(value) === signature(trimmed)) throw new Error("distinct Mission drafts share a retry key");
if (JSON.parse(signature(value)).mission !== value.mission) throw new Error("request payload changed Mission bytes");
if (issue(Object.assign({},value,{mission:" \n\t"}),3) === "") throw new Error("whitespace-only Mission was accepted");
`
	harness := `const vm=require("vm");const context={console};vm.createContext(context);` + "vm.runInContext(" + strconv.Quote(program) + ",context);"
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(harness)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("New team Mission draft: %v\n%s", err, output)
	}
}

func TestNewTeamNameRuleUsesServerProjection(t *testing.T) {
	// Regression for agent-message-queue-9xe4: the browser repeated the length
	// rule and recognized only collab, not every name the Go validator reserves.
	cfg := DefaultConfig()
	cfg.TeamRoots = newTeamTestRepositories()
	model := Model{Config: cfg}
	rawConfig, err := json.Marshal(newTeam(cfg.TeamRoots, nil))
	if err != nil {
		t.Fatal(err)
	}
	var projection map[string]any
	if err := json.Unmarshal(rawConfig, &projection); err != nil {
		t.Fatal(err)
	}
	type nameCase struct {
		Name string `json:"name"`
		Want string `json:"want"`
	}
	cases := []nameCase{{Name: "example-team"}, {Name: strings.Repeat("a", newTeamNameMaxBytes)}}
	for _, name := range []string{"collab", "agents", "bridge", "extensions", "meta", "threads"} {
		err := ValidateTeamName(name)
		if err == nil {
			t.Fatalf("Go validator accepted reserved name %q", name)
		}
		cases = append(cases, nameCase{Name: name, Want: err.Error()})
	}
	cases = append(cases, nameCase{
		Name: strings.Repeat("a", newTeamNameMaxBytes+1),
		Want: "Name must use 1–" + strconv.Itoa(newTeamNameMaxBytes) + " lowercase letters, digits, or internal hyphens.",
	})
	rawCases, err := json.Marshal(cases)
	if err != nil {
		t.Fatal(err)
	}
	var page strings.Builder
	if err := writeLiveHTML(&page, model, "test-authority", ""); err != nil {
		t.Fatal(err)
	}
	html := page.String()
	messageMarker := `data-reserved-name-error="`
	messageAt := strings.Index(html, messageMarker)
	if messageAt < 0 {
		t.Fatal("server reserved-name message is missing from the HTML")
	}
	message := html[messageAt+len(messageMarker):]
	message = message[:strings.Index(message, `"`)]
	message = strings.ReplaceAll(message, "&#34;", "")
	program := `
var config=` + string(rawConfig) + `;
var reservedNameError=` + strconv.Quote(message) + `;
config.reserved_name_error=function(name) { return reservedNameError.replace("__NAME__",JSON.stringify(name)); };
function repository(name) { return config.repositories.find(function(repo) { return repo.name === name; }); }
` + newTeamJSFunction(t, pageJS, "issue", "    function attempt") + `
var cases=` + string(rawCases) + `;
cases.forEach(function(test) {
  var got=issue({name:test.name,repository:"example",mission:"Ship it",coders:[]},7);
  if (got !== test.want) throw new Error(JSON.stringify(test.name)+": got "+JSON.stringify(got)+", want "+JSON.stringify(test.want));
});
`
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to exercise the New team name rule")
	}
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader("const vm=require('vm');const context={console};vm.createContext(context);vm.runInContext(" + strconv.Quote(program) + ",context);")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("New team browser and Go name rules disagree: %v\n%s", err, output)
	}
	pattern, ok := projection["name_pattern"].(string)
	if !ok || pattern == "" {
		t.Fatalf("server name pattern is missing from the page model: %s", rawConfig)
	}
	reserved, ok := projection["reserved_names"].([]any)
	if !ok || len(reserved) != 6 {
		t.Fatalf("server reserved names are missing from the page model: %s", rawConfig)
	}
	if !strings.Contains(html, `pattern="`+pattern+`"`) {
		t.Fatalf("HTML did not use the server name pattern %q", pattern)
	}
}

func TestNewTeamLaunchDecisionLabelsAndStartHover(t *testing.T) {
	choices := []TeamCreateChoice{}
	for _, kind := range []launchapi.RequiredActionKindV1{
		launchapi.RequiredActionTrustConfirmation, launchapi.RequiredActionStaleConversation,
		launchapi.RequiredActionRebindConfirmation, launchapi.RequiredActionUnsupportedCapability,
	} {
		choices = append(choices, TeamCreateChoice{ActionID: string(kind), Kind: string(kind), ReasonCode: "untrusted_config_digest", AllowedDecisions: []string{"abort"}})
	}
	for _, reason := range []string{"stale_conversation", "rebind_confirmation_required", "foreign_binding"} {
		choices = append(choices, TeamCreateChoice{ActionID: reason, Kind: string(launchapi.RequiredActionRebindConfirmation), ReasonCode: reason, AllowedDecisions: []string{"abort"}})
	}
	choices = append(choices, TeamCreateChoice{ActionID: "future", Kind: "future_launch_kind", ReasonCode: "future_reason", AllowedDecisions: []string{"future_decision_z", "abort"}})
	raw, err := json.Marshal(choices)
	if err != nil {
		t.Fatal(err)
	}
	program := `
var pendingChoice={choices:` + string(raw) + `};
var panel={hidden:true},note={children:[],textContent:"",replaceChildren:function(){this.children=[];},appendChild:function(node){this.children.push(node);}};
var list={children:[],replaceChildren:function(){this.children=[];},appendChild:function(node){this.children.push(node);}};
var page={querySelector:function(selector){
  if (selector === ".newteam-decisions") return panel;
  if (selector === "[data-new-team-choices]") return list;
  if (selector === "[data-new-team-decision-note]") return note;
  return null;
}};
var document={createElement:function(){return {dataset:{}};}};
` + newTeamJSFunction(t, pageJS, "renderChoices", "    function presentChoices") + `
renderChoices();
var text=note.children.map(function(node){return node.textContent;}).join(" ")+" "+list.children.map(function(node){return node.textContent;}).join(" ");
if (note.children.length !== pendingChoice.choices.length+1) throw new Error("launch reasons or hidden-choice notice are not one per line");
` + strings.Join(func() []string {
		checks := []string{}
		for _, choice := range choices {
			checks = append(checks, "if (text.includes("+strconv.Quote(choice.Kind)+")) throw new Error("+strconv.Quote("raw launch kind was shown: "+choice.Kind)+");")
		}
		return checks
	}(), "\n") + `
for (const expected of ["Launch trust","Previous conversation","Existing launch","Unsupported capability","Launch decision","Confirm the exact launch configuration before trusting it.","The previous conversation is stale. Start fresh once, or abort.","Confirm the existing launch before rebinding it.","The existing launch belongs to another queue or project. Choose an offered action.","A newer AMQ offered a choice this board does not know."]) {
  if (!text.includes(expected)) throw new Error("missing plain launch words: "+expected+" in "+text);
}
var futureButtons=list.children.filter(function(node){return node.dataset.newTeamChoiceIndex === pendingChoice.choices.length-1;});
if (futureButtons.length !== 1 || futureButtons[0].dataset.newTeamDecision !== "abort") throw new Error("unknown launch offered more than Abort");
if (text.includes("future_reason") || text.includes("future_decision_z") || text.includes("_") || text.includes("board log")) throw new Error("unmapped code or a missing log was shown: "+text);
`
	harness := `
const vm = require("vm");
const context = {console};
vm.createContext(context);
` + "vm.runInContext(" + strconv.Quote(program) + ", context);"
	cmd := exec.Command("node", "-")
	cmd.Stdin = strings.NewReader(harness)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("New team launch labels: %v\n%s", err, output)
	}
	if !strings.Contains(pageCSS, ".newteam-start:not(:disabled):hover, .newteam-start:not(:disabled):active { border-color: var(--ink); background: var(--ink); color: var(--page); }") {
		t.Fatal("Start hover does not preserve its contrasting colors")
	}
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
			ActionID: actionID, Recipient: "example-team-lead", ID: "real-controller-message", Thread: "p2p/example-team-lead__user", Outcome: "done",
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
		{Name: "terminal launch undo", Status: 409, Want: "terminal", Answer: AnswerResult{
			ActionID: actionID, Session: "example-team", Outcome: "launch undone", Reason: "launch undone; the session name example-team stays used; choose a new name",
		}},
		{Name: "terminal refused launch", Status: 409, Want: "terminal", Answer: AnswerResult{
			ActionID: actionID, Session: "example-team", Outcome: "refused", Reason: "Launch aborted",
		}},
		{Name: "non-final setup failure", Status: 409, Want: "nonfinal", Answer: AnswerResult{
			ActionID: actionID, Session: "example-team", Reason: "setup preview failed",
		}},
		{Name: "retryable failed undo", Status: 502, Want: "retry_undo", Answer: AnswerResult{
			ActionID: actionID, Session: "example-team", Outcome: "compensating", Indeterminate: true, Reason: "launch undo did not complete; retry this action",
		}},
	}
	raw, err := json.Marshal(cases)
	if err != nil {
		t.Fatal(err)
	}
	program := `
const actionID = ` + strconv.Quote(actionID) + `;
const cases = ` + string(raw) + `;
var pending=false,pendingChoice=null,live=true;
var savedUncertain=false,lastText="",lastError=false,presented=null,cleared=0;
function clearAttempt() { cleared++; }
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
  savedUncertain=false;lastText="";lastError=false;presented=null;pendingChoice=null;pending=false;cleared=0;
  nameField.value="original";missionField.value="original";
  receiveTeam({name:"example-team"},actionID,{ok:item.Status>=200 && item.Status<300,status:item.Status,reply:item.Answer});
  update(false);
  const actual=JSON.stringify({savedUncertain,lastText,lastError,presented,cleared,disabled:start.disabled,hidden:start.hidden});
  if (item.Want === "success") {
    if (savedUncertain || start.disabled || start.hidden || lastError || !lastText.includes(item.Answer.id)) throw new Error(item.Name+": success was not accepted: "+actual);
  } else if (item.Want === "choice") {
    if (!presented || !start.hidden || !start.disabled || savedUncertain || lastError) throw new Error(item.Name+": native choices were not presented: "+actual);
  } else if (item.Want === "uncertain") {
    if (presented || !savedUncertain || !start.disabled || !lastError || !lastText.includes(item.Answer.reason)) throw new Error(item.Name+": uncertainty was not preserved: "+actual);
  } else if (item.Want === "terminal") {
    if (presented || savedUncertain || start.disabled || cleared !== 1 || !lastError || !lastText.includes(item.Answer.reason)) throw new Error(item.Name+": terminal outcome kept the attempt locked: "+actual);
  } else if (item.Want === "nonfinal" || item.Want === "retry_undo") {
    if (presented || savedUncertain || start.disabled || cleared !== 0 || !lastError || !lastText.includes(item.Answer.reason)) throw new Error(item.Name+": retry lost its action or disabled Start: "+actual);
  } else {
    if (presented || savedUncertain || start.disabled || cleared !== 1 || !lastError || !lastText.includes(item.Answer.reason)) throw new Error(item.Name+": anonymous refusal disabled Start: "+actual);
  }
}
`
	harness := `
const vm = require("vm");
const context = {TextEncoder,Date,console};
context.globalThis=context;
vm.createContext(context);
` + "vm.runInContext(" + strconv.Quote(program) + ", context);"
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(harness)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("New team response handling: %v\n%s", err, output)
	}
}
