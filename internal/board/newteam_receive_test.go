package board

import (
	"encoding/json"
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
		start = strings.Index(source, "    async function "+name+"(")
	}
	if start < 0 {
		t.Fatalf("New team function %s is missing", name)
	}
	end := strings.Index(source[start:], next)
	if end < 0 {
		t.Fatalf("New team function %s has no matching boundary", name)
	}
	return source[start : start+end]
}

func runNewTeamNode(t *testing.T, program string) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to exercise the New team browser")
	}
	harness := `const vm=require("vm");const context={console,TextEncoder,Date};context.globalThis=context;vm.createContext(context);` +
		"vm.runInContext(" + strconv.Quote(program) + ",context);"
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(harness)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("New team browser: %v\n%s", err, output)
	}
	return string(output)
}

// Review finding: a merged catalog could lose a saved seat's harness alias.
func TestNewTeamDraftRecoversSavedLeadModelFromMergedProvider(t *testing.T) {
	program := `
var repo={name:"products",harness:"claude",lead_model:"claude-opus-5-5",harnesses:[
 {harness:"claude",models:[{alias:"opus",id:"claude-opus-5-5"}]},
 {harness:"pi",models:[{alias:"fast",id:"openai/gpt-fast"}]}
]};
var leadHarness={value:""},leadModel={value:""},config={max_coders:2};
var rows={replaceChildren:function(){},appendChild:function(){}};
function catalog(repo,harness){return (repo.harnesses||[]).find(function(entry){return entry.harness===harness;});}
function fillModels(select,repo,harness,selected){select.value=selected;}
function appendRow(){}
function updateEmpty(){}
var document={createElement:function(){return {};}};
` + newTeamJSFunction(t, pageJS, "renderSavedSeats", "    function seats") + `
if(!renderSavedSeats(repo,[{type:"lead",harness:"missing",model:"openai/gpt-fast"}])){throw new Error("saved lead was rejected");}
if(leadHarness.value!=="pi"||leadModel.value!=="openai/gpt-fast"){throw new Error("saved lead changed: "+leadHarness.value+":"+leadModel.value);}
`
	runNewTeamNode(t, program)
}

func TestNewTeamDraftPreservesMissionVerbatim(t *testing.T) {
	config, err := json.Marshal(newTeam(newTeamTestRepositories(), nil))
	if err != nil {
		t.Fatal(err)
	}
	program := `
var nameField={value:"example-team"},repoField={value:"example"},missionField={value:"    preserve indentation\n"};
var leadHarness={value:"claude"},leadModel={value:"claude-opus-5-5"},launcherField={value:"ghostty"};
function seats() { return [{type:"lead",harness:"claude",model:"claude-opus-5-5"}]; }
var config=` + string(config) + `;
var namePattern=new RegExp(config.name_pattern);
function repository() { return config.repositories[0]; }
function catalog(repo, harness) { return repo.harnesses.find(function(entry) { return entry.harness === harness; }); }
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
	runNewTeamNode(t, program)
}

func TestNewTeamNameRuleUsesServerProjection(t *testing.T) {
	// PR #2802 and agent-message-queue-9xe4: the browser repeated the length
	// rule, omitted reserved names, and changed error text.
	cfg := DefaultConfig()
	cfg.TeamRoots = newTeamTestRepositories()
	model := Model{Config: cfg}
	rawConfig, err := json.Marshal(newTeam(cfg.TeamRoots, nil))
	if err != nil {
		t.Fatal(err)
	}
	type nameCase struct {
		Name string `json:"name"`
		Want string `json:"want"`
	}
	invalidName := "Name must use 1–" + strconv.Itoa(newTeamNameMaxBytes) + " lowercase letters, digits, or internal hyphens."
	cases := []nameCase{{Name: "example-team"}, {Name: "constructor"},
		{Name: strings.Repeat("a", newTeamNameMaxBytes)}, {Name: strings.Repeat("a", newTeamNameMaxBytes+1), Want: invalidName}, {Name: "invalid-", Want: invalidName}}
	for name, message := range newTeamReservedNames {
		err := ValidateTeamName(name)
		if err == nil || err.Error() != message {
			t.Fatalf("reserved-name validator for %q = %v, projection %q", name, err, message)
		}
		cases = append(cases, nameCase{Name: name, Want: message})
	}
	rawCases, err := json.Marshal(cases)
	if err != nil {
		t.Fatal(err)
	}
	program := `
var config=` + string(rawConfig) + `;
var namePattern=new RegExp(config.name_pattern);
function repository(name) { return config.repositories.find(function(repo) { return repo.name === name; }); }
function catalog(repo, harness) { return repo.harnesses.find(function(entry) { return entry.harness === harness; }); }
` + newTeamJSFunction(t, pageJS, "issue", "    function attempt") + `
var cases=` + string(rawCases) + `;
cases.forEach(function(test) {
  var got=issue({name:test.name,repository:"example",mission:"Ship it",launcher:"ghostty",seats:[{type:"lead",harness:"claude",model:"claude-sonnet-example"}]},7);
  if (got !== test.want) throw new Error(JSON.stringify(test.name)+": got "+JSON.stringify(got)+", want "+JSON.stringify(test.want));
});
try { new RegExp("^(?:"+config.name_pattern+")$", "v"); }
catch (error) { throw new Error("HTML pattern is invalid under the browser v flag: "+error.message); }
`
	runNewTeamNode(t, program)
	var page strings.Builder
	if err := writeLiveHTML(&page, model, "test-authority", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), `pattern="`+newTeamNamePattern+`"`) {
		t.Fatalf("HTML did not use the server name pattern %q", newTeamNamePattern)
	}
}

func TestNewTeamLaunchDecisionLabelsAndStartHover(t *testing.T) {
	choices := []TeamCreateChoice{{ActionID: "trust", Kind: string(launchapi.RequiredActionTrustConfirmation), ReasonCode: "trust_confirmation_required", AllowedDecisions: []string{"trust_exact_subject"},
		Authority: []string{"builder: disables Codex approval prompts and sandbox enforcement (--yolo)", `builder: runs through wrapper env with args ["MODE=team"]`}}}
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
if (note.children.length !== pendingChoice.choices.length+4) throw new Error("launch reasons, authority or hidden-choice notice are not one per line");
for (const expected of ["Authority:", "  builder: disables Codex approval prompts and sandbox enforcement (--yolo)", '  builder: runs through wrapper env with args [\"MODE=team\"]']) {
  if (!text.includes(expected)) throw new Error("missing granted authority: "+expected);
}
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
	runNewTeamNode(t, program)
}

func TestNewTeamBuildsSchemaTwoRequestForMixedProviders(t *testing.T) {
	repository := newTeamTestRepositories()[0]
	repository.HarnessModels = map[string]map[string]string{
		"codex": {"gpt": "gpt-5.5"}, "agy": {"pro": "gemini-3-pro"}, "pi": {"gpt": "openai/gpt-5.5:high"},
	}
	validated, err := ValidateSchema2TeamRepository(repository)
	if err != nil {
		t.Fatal(err)
	}
	config, err := json.Marshal(newTeam([]TeamRepository{validated}, nil))
	if err != nil {
		t.Fatal(err)
	}
	program := `var config=` + string(config) + `;
` + newTeamJSFunction(t, pageJS, "signature", "    function issue") + `
var value={name:"mixed",repository:"example",mission:"Read.",launcher:"ghostty",seats:[
  {type:"lead",harness:"claude",model:"claude-opus-5-5"},
  {type:"coder",harness:"codex",model:"gpt-5.5"},
  {type:"coder",harness:"agy",model:"gemini-3-pro"},
  {type:"coder",harness:"pi",model:"openai/gpt-5.5:high"}
]};
console.log(signature(value));
`
	var request TeamCreateRequest
	raw := strings.TrimSpace(runNewTeamNode(t, program))
	if err := json.Unmarshal([]byte(raw), &request); err != nil {
		t.Fatal(err)
	}
	if request.SchemaVersion != 2 || len(request.Seats) != 4 || request.Launcher != "ghostty" {
		t.Fatalf("mixed request = %+v", request)
	}
	for index, want := range [][2]string{{"lead", "claude"}, {"coder", "codex"}, {"coder", "agy"}, {"coder", "pi"}} {
		if request.Seats[index].Type != want[0] || request.Seats[index].Harness != want[1] {
			t.Fatalf("seat %d = %+v", index, request.Seats[index])
		}
	}
	if _, err := DecodeTeamCreatePayload(raw); err != nil {
		t.Fatalf("production decoder refused mixed request: %v", err)
	}
}

// Preview and Start preserve the exact request and invalidate edited confirmations.
func TestNewTeamPreviewThenConfirmedStart(t *testing.T) {
	actionID := "A-01234567-fedcba098765"
	program := newTeamJSFunction(t, pageJS, "signature", "    function issue") +
		newTeamJSFunction(t, pageJS, "requestPreview", "    function startPayload") +
		newTeamJSFunction(t, pageJS, "startPayload", "    function startEnvelope") +
		newTeamJSFunction(t, pageJS, "startEnvelope", "    async function requestStart") +
		newTeamJSFunction(t, pageJS, "requestStart", "    function clearPrepared") +
		newTeamJSFunction(t, pageJS, "clearPrepared", "    function previewText") + `
var calls=[];
var page={dataset:{writeToken:"fixture-writer"}};
var prepared=null;
var value={name:"mixed",repository:"example",mission:"Read.",launcher:"ghostty",seats:[{type:"lead",harness:"claude",model:"claude-opus-5-5"}]};
var previewReply={action_id:` + strconv.Quote(actionID) + `,payload:{action_id:` + strconv.Quote(actionID) + `,request:signature(value),
  previewed_at:"2026-12-20T00:00:00Z",confirmation_digest:"dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"}};
function fetch(path,options) {
  calls.push({path:path,body:JSON.parse(options.body)});
  if (calls.length === 1) return Promise.resolve({ok:true,status:200,json:async function(){return previewReply;}});
  return Promise.resolve({ok:true,status:200,json:async function(){return {action_id:previewReply.action_id,id:"message-one"};}});
}
(async function(){
  var previewOutcome=await requestPreview(value);
  if (!previewOutcome.ok) throw new Error("server Preview request failed");
  prepared=previewOutcome.reply.payload;
  value.mission="Changed";
  if (startPayload(value) !== null) throw new Error("edited form reused the confirmation");
  value.mission="Read.";
  var started=await requestStart(value);
  if (!started.ok || calls.length !== 2) throw new Error("Preview did not lead to one Start");
  console.log(JSON.stringify(calls));
})();
`
	output := runNewTeamNode(t, program)
	line := strings.TrimSpace(strings.Split(output, "\n")[0])
	var calls []struct {
		Body struct {
			Action  string `json:"action"`
			Payload string `json:"payload"`
		} `json:"body"`
	}
	if err := json.Unmarshal([]byte(line), &calls); err != nil || len(calls) != 2 {
		t.Fatalf("browser calls = %s, %v", output, err)
	}
	if calls[0].Body.Action != ActionTeamCreatePreview || calls[1].Body.Action != ActionTeamCreate {
		t.Fatalf("browser actions = %+v", calls)
	}
	var previewRequest TeamCreateRequest
	if err := json.Unmarshal([]byte(calls[0].Body.Payload), &previewRequest); err != nil || previewRequest.SchemaVersion != 2 {
		t.Fatalf("Preview payload = %+v, %v", previewRequest, err)
	}
	if _, err := DecodeTeamCreateBrowserStartPayload(calls[1].Body.Payload); err != nil {
		t.Fatalf("Start envelope failed production decoding: %v", err)
	}
}

func TestNewTeamPasskeyStartWithoutResponseIsUncertain(t *testing.T) {
	// PR #2816 review: a passkey Start with no final response left the owner
	// with an enabled Start button instead of an uncertain saved action.
	block := pageScriptBlock(t, `    var confirmStart = page.querySelector("[data-new-team-confirm-start]");`, "\n    var saved = readStore()")
	program := `
var prepared={action_id:"A-01234567-fedcba098765",passkey_required:true},pending=false,pendingChoice=null;
var value={name:"example-team"},uncertain="";
var confirmStart={addEventListener:function(kind,listener){this.listener=listener;},setAttribute:function(){},removeAttribute:function(){}};
var page={dataset:{writeToken:"fixture-writer"},querySelector:function(){return confirmStart;}};
function draft(){return value;}
function startPayload(){return "payload";}
function startEnvelope(){return {action:"team.create"};}
function lockForm(){}
function showResult(){}
async function signoff(){return {response:null,reply:null};}
function receiveTeam(){throw new Error("missing response reached receiveTeam");}
function markUncertain(value,id,text){uncertain=text;}
function updateEmpty(){}
function update(){}
` + block + `
(async function(){
  await confirmStart.listener();
  if (uncertain !== "No response. The action may have run.") throw new Error("missing response was not marked uncertain: "+uncertain);
  if (pending) throw new Error("missing response left Start pending");
})()
`
	runNewTeamNode(t, program)
}

func TestNewTeamChangeAfterPreviewKeepsCheckAndStartVisible(t *testing.T) {
	// PR #2816 review: one change after Preview computed the Start visibility
	// from the stale prepared value and hid both Start buttons.
	blocks := newTeamJSFunction(t, pageJS, "clearPrepared", "    function previewText") +
		newTeamJSFunction(t, pageJS, "update", "    page.addEventListener(\"input\"")
	program := `
var prepared={action_id:"A-01234567-fedcba098765"},pending=false,pendingChoice=null,live=true;
var panel={hidden:false},confirm={disabled:false},start={hidden:false,disabled:false,title:""};
var missionCount={textContent:""},result={textContent:"old",classList:{remove:function(){}}};
var page={dataset:{writeToken:"fixture-writer"},querySelector:function(selector){
  if(selector === "[data-new-team-preview]")return panel;
  if(selector === "[data-new-team-confirm-start]")return confirm;
  return null;
}};
var config={mission_max_characters:4000};
function draft(){return {name:"example-team",mission:"Mission"};}
function issue(){return "";}
function attempt(){return null;}
function readStore(){return {attempts:[]};}
function syncDraft(){}
` + blocks + `
update(true);
if (prepared !== null || !panel.hidden) throw new Error("change retained the old Preview");
if (start.hidden) throw new Error("change hid Check and start");
if (!confirm.disabled) throw new Error("change left the stale confirmed Start enabled");
`
	runNewTeamNode(t, program)
}

func TestNewTeamCreatesSignoffBeforeInitialization(t *testing.T) {
	// PR #2816 review: creating the signoff flow inside the Inbox branch made
	// passkey Start unavailable when the configured pages omitted Inbox.
	initialization := pageScriptBlock(t, "  function initializeNewTeam() {", "\n\n  if (!live)")
	listener := pageScriptBlock(t, `    var confirmStart = page.querySelector("[data-new-team-confirm-start]");`, "\n    var saved = readStore()")
	program := `
var signoffCalls=0,received=null,uncertain="";
var navigator={credentials:{}};
var window={setTimeout:function(){},clearTimeout:function(){}};
var document={getElementById:function(){return null;}};
function fetch(){}
function amqSignoffFlow(){return async function(){
  signoffCalls++;
  return {response:{ok:true,status:200},reply:{action_id:"A-01234567-fedcba098765"}};
};}
` + initialization + `
var prepared={action_id:"A-01234567-fedcba098765",passkey_required:true},pending=false,pendingChoice=null;
var value={name:"example-team"};
var confirmStart={addEventListener:function(kind,listener){this.listener=listener;},setAttribute:function(){},removeAttribute:function(){}};
var page={dataset:{writeToken:"fixture-writer"},querySelector:function(){return confirmStart;}};
function draft(){return value;}
function startPayload(){return "payload";}
function startEnvelope(){return {action:"team.create"};}
function lockForm(){}
function showResult(){}
function receiveTeam(value,id,outcome){received=outcome;}
function markUncertain(value,id,text){uncertain=text;}
function updateEmpty(){}
function update(){}
` + listener + `
(async function(){
  await confirmStart.listener();
  if (signoffCalls !== 1 || !received || received.status !== 200) {
    throw new Error("passkey Start did not reach signoff without Inbox: "+JSON.stringify({signoffCalls,received,uncertain}));
  }
})()
`
	runNewTeamNode(t, program)
}

func TestNewTeamAddCoderCopiesProviderAndModel(t *testing.T) {
	// PR #2816 review: Add a coder copied the last model but reset its provider,
	// leaving a model ID that the new provider did not configure.
	block := pageScriptBlock(t, `    add.addEventListener("click", function () {`, "\n    rows.addEventListener(\"click\"")
	program := `
var repoField={value:"example"},appended=null;
var add={addEventListener:function(kind,listener){this.listener=listener;}};
var rows={querySelectorAll:function(selector){
  if(selector === ".newteam-coder-select")return [{value:"gpt-5.5"}];
  if(selector === ".newteam-seat-harness")return [{value:"codex"}];
  return [];
}};
function repository(){return {harness:"claude",lead_model:"claude-opus-5-5"};}
function appendRow(repo,model,focus,harness){appended={model:model,harness:harness};}
function updateEmpty(){}
function update(){}
` + block + `
add.listener();
if (!appended || appended.model !== "gpt-5.5" || appended.harness !== "codex") {
  throw new Error("Add a coder did not copy provider and model: "+JSON.stringify(appended));
}
`
	runNewTeamNode(t, program)
}

func newTeamSelect() string {
	return `{children:[],value:"",replaceChildren:function(){this.children=[];this.value="";},appendChild:function(option){this.children.push(option);if(option.selected||this.children.length===1)this.value=option.value;},setAttribute:function(){}}`
}

func TestNewTeamSecondRepositoryRebuildsChoices(t *testing.T) {
	// PR #2816 review: selecting a second repository retained the first root's
	// launcher and provider options, so the form could not prepare its team.
	alpha := newTeamTestRepositories()[0]
	alpha.Name = "alpha"
	alpha.Models["opus"] = newTeamClaudeModelID
	beta := TeamRepository{Name: "beta", ProjectRoot: "/srv/beta", Harness: "codex",
		Models: map[string]string{"gpt": "gpt-5.5"}, DefaultCoders: []string{"gpt"}, LauncherPreference: []string{"tmux", "commands"}}
	for index, repository := range []TeamRepository{alpha, beta} {
		validated, err := ValidateSchema2TeamRepository(repository)
		if err != nil {
			t.Fatal(err)
		}
		if index == 0 {
			alpha = validated
		} else {
			beta = validated
		}
	}
	raw, err := json.Marshal(newTeam([]TeamRepository{alpha, beta}, nil))
	if err != nil {
		t.Fatal(err)
	}
	program := `
var view=` + string(raw) + `;
var config={repositories:view.repositories};
var repoField={value:"beta"},leadHarness=` + newTeamSelect() + `,leadModel=` + newTeamSelect() + `,launcherField=` + newTeamSelect() + `;
var rendered=[];
function repository(name) { return config.repositories.find(function(repo) { return repo.name === name; }); }
function renderRows(repo, aliases) { rendered=[repo.name,aliases.join(",")]; }
var document={createElement:function(){return {};}};
` + newTeamJSFunction(t, pageJS, "catalog", "    function filterFolders") + `
renderRepository(repository("beta"));
if (leadHarness.value !== "codex" || leadModel.value !== "gpt-5.5" || launcherField.value !== "tmux") {
  throw new Error("second root defaults were not selected: "+JSON.stringify([leadHarness.value,leadModel.value,launcherField.value]));
}
if (launcherField.children.length !== 1 || launcherField.children[0].value !== "tmux" || leadHarness.children.length !== 1 || leadHarness.children[0].value !== "codex") {
  throw new Error("second root retained first root options");
}
if (rendered.join(":") !== "beta:gpt") throw new Error("second root coder rows were not rebuilt: "+rendered.join(":"));
`
	runNewTeamNode(t, program)
}

func TestNewTeamMissingDefaultModelRequiresChoice(t *testing.T) {
	// PR #2816 review: a Claude default absent from the catalog silently became
	// the first catalog model instead of requiring an explicit owner choice.
	repository := newTeamTestRepositories()[0]
	validated, err := ValidateSchema2TeamRepository(repository)
	if err != nil {
		t.Fatal(err)
	}
	view := newTeam([]TeamRepository{validated}, nil)
	if len(view.Repositories) != 1 || view.Repositories[0].LeadModel != "" {
		t.Fatalf("unconfigured lead default = %+v", view.Repositories)
	}
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	program := `
var view=` + string(raw) + `;
var config={repositories:view.repositories};
var repoField={value:"example"},leadHarness=` + newTeamSelect() + `,leadModel=` + newTeamSelect() + `,launcherField=` + newTeamSelect() + `;
function repository(name) { return config.repositories[0]; }
function renderRows() {}
var document={createElement:function(){return {};}};
` + newTeamJSFunction(t, pageJS, "catalog", "    function filterFolders") + `
renderRepository(repository("example"));
if (leadModel.value !== "") throw new Error("browser silently chose "+leadModel.value);
if (!leadModel.children.length || leadModel.children[0].value !== "" || !leadModel.children[0].selected) {
  throw new Error("browser has no explicit model-choice placeholder");
}
`
	runNewTeamNode(t, program)
}

func TestNewTeamInitializationFailureIsContained(t *testing.T) {
	// PR #2816 review: a New team initialization exception prevented all later
	// Inbox, signoff, and answer event wiring from running.
	block := pageScriptBlock(t, "  function startNewTeam() {", "\n\n  if (!live)")
	program := `
var document={querySelector:function(){return {textContent:"",classList:{toggle:function(){}}};}};
function initializeNewTeam() { throw new Error("broken New team fixture"); }
` + block
	runNewTeamNode(t, program)
}

func TestNewTeamContinuesRealLaunchChoice(t *testing.T) {
	// PR #2816 review: a native launch choice became an uncertain result instead
	// of continuing the exact confirmed Start with its action ID and decision.
	actionID := "A-01234567-fedcba098765"
	program := newTeamJSFunction(t, pageJS, "signature", "    function issue") +
		newTeamJSFunction(t, pageJS, "startPayload", "    function renderChoices") +
		newTeamJSFunction(t, pageJS, "presentChoices", "    function startEnvelope") +
		newTeamJSFunction(t, pageJS, "startEnvelope", "    async function requestStart") +
		newTeamJSFunction(t, pageJS, "requestStart", "    function clearPrepared") +
		newTeamJSFunction(t, pageJS, "chooseDecision", "    function update") + `
var pending=false,pendingChoice=null,prepared=null,received=null,call=null;
var value={name:"mixed",repository:"example",mission:"Read.",launcher:"ghostty",seats:[{type:"lead",harness:"claude",model:"claude-opus-5-5"}]};
var actionID=` + strconv.Quote(actionID) + `,choiceID="sha256:1111111111111111111111111111111111111111111111111111111111111111";
prepared={action_id:actionID,previewed_at:"2026-12-20T00:00:00Z",confirmation_digest:"dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd",request:signature(value)};
if(!presentChoices(value,actionID,[{action_id:choiceID,kind:"stale_conversation_decision",reason_code:"stale_conversation",allowed_decisions:["fresh_once","abort"]}]))throw new Error("production choices rejected the pending launch fixture");
var page={dataset:{writeToken:"fixture-writer"},querySelectorAll:function(){return [];}};
function lockForm() {}
function renderChoices() {}
function showResult() {}
function update() {}
function receiveTeam(value,id,outcome) { received=outcome; }
function markUncertain(value,id,text) { throw new Error(text); }
function fetch(path,options) {
  call={path:path,body:JSON.parse(options.body)};
  return Promise.resolve({ok:true,status:200,json:async function(){return {action_id:actionID,id:"message-one"};}});
}
(async function(){
  await chooseDecision(0,"fresh_once");
  if (!call || call.body.item !== choiceID || call.body.option !== "fresh_once") throw new Error("launch decision was not submitted: "+JSON.stringify(call));
  if (call.body.action !== "team.create" || call.body.action_id !== actionID || call.body.payload !== startPayload(value)) throw new Error("decision did not continue the confirmed Start");
  if (!received || !received.ok) throw new Error("decision result was not received");
})();
`
	runNewTeamNode(t, program)
}

func TestNewTeamReceivesRealActionOutcomes(t *testing.T) {
	// PR #2816 review: the confirmed-Start rewrite dropped coverage for the
	// receiveTeam success, refusal, uncertain, and retry outcomes.
	actionID := "A-01234567-fedcba098765"
	shellMission := "Keep \"double quotes\", 'single quotes', $HOME,\nand `backticks` literal"
	cases := []struct {
		Name     string
		Status   int
		Answer   AnswerResult
		Want     string
		Mission  string
		WantText string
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
			ActionID: actionID, Session: "example-team", Outcome: "launch undone",
			Reason: "launch undone: launch failed; the session name example-team stays used; choose a new name to start again",
		}},
		{Name: "terminal refused launch", Status: 409, Want: "terminal", Answer: AnswerResult{
			ActionID: actionID, Session: "example-team", Outcome: "refused", Reason: "Launch aborted",
		}},
		{Name: "non-final setup failure", Status: 409, Want: "nonfinal", Answer: AnswerResult{
			ActionID: actionID, Session: "example-team", Reason: "setup preview failed",
		}},
		{Name: "retryable failed undo", Status: 502, Want: "retry_undo", Mission: "Ship the release",
			WantText: "Launch undo did not complete. Resume it in the owner terminal: amq team new --action-id " + actionID + " --mission 'Ship the release'",
			Answer: AnswerResult{
				ActionID: actionID, Session: "example-team", Outcome: "compensating", Indeterminate: true,
				Reason: "launch undo did not complete; retry this action to finish closing the session and removing only this team's files",
			}},
		{Name: "retryable failed undo quotes Mission", Status: 502, Want: "retry_undo", Mission: shellMission,
			WantText: "Launch undo did not complete. Resume it in the owner terminal: amq team new --action-id " + actionID + " --mission 'Keep \"double quotes\", '\\''single quotes'\\'', $HOME,\nand `backticks` literal'",
			Answer: AnswerResult{
				ActionID: actionID, Session: "example-team", Outcome: "compensating", Indeterminate: true,
				Reason: "launch undo did not complete; retry this action to finish closing the session and removing only this team's files",
			}},
	}
	raw, err := json.Marshal(cases)
	if err != nil {
		t.Fatal(err)
	}
	blocks := pageScriptBlock(t, "  function quoteArg(", "  document.addEventListener(\"input\"") +
		newTeamJSFunction(t, pageJS, "markUncertain", "    async function requestPreview") +
		newTeamJSFunction(t, pageJS, "receiveTeam", "    function update") +
		newTeamJSFunction(t, pageJS, "update", "    page.addEventListener(\"input\"")
	program := `
const actionID=` + strconv.Quote(actionID) + `,cases=` + string(raw) + `;
var pending=false,pendingChoice=null,prepared=null,live=true;
var savedUncertain=false,lastText="",lastError=false,presented=null,cleared=0;
var nameField={value:"original"},missionField={value:"original"},repoField={value:"example"};
var start={disabled:false,hidden:false,title:""},confirm={disabled:false},missionCount={textContent:""};
var result={textContent:"",classList:{toggle:function(){},remove:function(){}}};
var page={dataset:{writeToken:"fixture-writer"},querySelector:function(selector){return selector === "[data-new-team-confirm-start]" ? confirm : null;}};
var config={mission_max_characters:4000};
function renderChoices() {}
function clearPrepared() { prepared=null; }
function clearAttempt() { cleared++;clearPrepared(); }
function resetForm() { nameField.value="";missionField.value=""; }
function draft() { return {name:"example-team",repository:"example",mission:"Mission",launcher:"ghostty",seats:[{type:"lead",harness:"claude",model:"claude-opus-5-5"}]}; }
function issue() { return ""; }
function attempt() { return {id:actionID,uncertain:savedUncertain}; }
function saveAttempt(value,id,uncertain) { savedUncertain=uncertain; }
function readStore() { return {attempts:[]}; }
function syncDraft() {}
function showResult(text,error) { lastText=text;lastError=error; }
function presentChoices(value,id,choices) {
  if (!Array.isArray(choices) || !choices.length || !choices[0].action_id) return false;
  pendingChoice=choices;presented=choices;return true;
}
` + blocks + `
for (const item of cases) {
  savedUncertain=false;lastText="";lastError=false;presented=null;pendingChoice=null;prepared=null;pending=false;cleared=0;
  nameField.value="original";missionField.value="original";start.disabled=false;start.hidden=false;
  receiveTeam({name:"example-team",mission:item.Mission},actionID,{ok:item.Status>=200 && item.Status<300,status:item.Status,reply:item.Answer});
  update(false);
  const actual=JSON.stringify({savedUncertain,lastText,lastError,presented,cleared,disabled:start.disabled,hidden:start.hidden});
  if (item.Want === "success") {
    if (savedUncertain || start.disabled || start.hidden || lastError || !lastText.includes(item.Answer.id)) throw new Error(item.Name+": success was not accepted: "+actual);
  } else if (item.Want === "choice") {
    if (!presented || !start.hidden || !start.disabled || savedUncertain || lastError) throw new Error(item.Name+": native choices were not presented: "+actual);
  } else if (item.Want === "uncertain") {
    if (presented || !savedUncertain || !start.disabled || !lastError || !lastText.includes(item.Answer.reason)) throw new Error(item.Name+": uncertainty was not preserved: "+actual);
  } else if (item.Want === "terminal" || item.Want === "refusal") {
    if (presented || savedUncertain || start.disabled || cleared !== 1 || !lastError || !lastText.includes(item.Answer.reason)) throw new Error(item.Name+": terminal outcome kept the attempt locked: "+actual);
  } else if (item.Want === "retry_undo") {
    if (presented || !savedUncertain || !start.disabled || cleared !== 0 || !lastError || lastText !== item.WantText) throw new Error(item.Name+": compensation did not show one readable resume command: "+actual);
  } else {
    if (presented || savedUncertain || start.disabled || cleared !== 0 || !lastError || !lastText.includes(item.Answer.reason)) throw new Error(item.Name+": retry lost its action or disabled Start: "+actual);
  }
}
`
	runNewTeamNode(t, program)
}
