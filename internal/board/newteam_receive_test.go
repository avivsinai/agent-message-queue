package board

import (
	"encoding/json"
	"os/exec"
	"strconv"
	"strings"
	"testing"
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
function repository() { return config.writer_repositories[0]; }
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
	// Review finding: agent-message-queue-9xe4 and PR #2802 found that the browser
	// repeated the length rule, omitted reserved names, and changed error text.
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
function repository(name) { return config.writer_repositories.find(function(repo) { return repo.name === name; }); }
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

// Review finding: New team form review found that a root without launchers made the page script throw instead of explaining the problem.
func TestNewTeamRootWithoutLauncherShowsReason(t *testing.T) {
	repository := newTeamTestRepositories()[0]
	repository.LauncherPreference = nil
	validated, err := ValidateSchema2TeamRepository(repository)
	if err != nil {
		t.Fatal(err)
	}
	config, err := json.Marshal(newTeam([]TeamRepository{validated}, nil))
	if err != nil {
		t.Fatal(err)
	}
	program := `var config=` + string(config) + `;
function repository(name) { return config.writer_repositories.find(function(repo) { return repo.name === name; }); }
function catalog(repo, harness) { return repo.harnesses.find(function(entry) { return entry.harness === harness; }); }
var namePattern=new RegExp(config.name_pattern);
` + newTeamJSFunction(t, pageJS, "issue", "    function attempt") + `
var reason=issue({name:"example-team",repository:"example",mission:"Ship it",launcher:"",seats:[{type:"lead",harness:"claude",model:"claude-sonnet-example"}]},7);
if (!reason.includes("managed launcher")) throw new Error("missing launcher reason: "+reason);
`
	runNewTeamNode(t, program)
}

// Review finding: New team form review found that the Preview fixture allowed passkey-free trust and omitted production trust facts.
func TestNewTeamPreviewThenConfirmedStart(t *testing.T) {
	actionID := "A-01234567-fedcba098765"
	program := newTeamJSFunction(t, pageJS, "signature", "    function issue") +
		newTeamJSFunction(t, pageJS, "requestPreview", "    function startPayload") +
		newTeamJSFunction(t, pageJS, "startPayload", "    function startEnvelope") +
		newTeamJSFunction(t, pageJS, "startEnvelope", "    async function requestStart") +
		newTeamJSFunction(t, pageJS, "requestStart", "    function clearPrepared") +
		newTeamJSFunction(t, pageJS, "clearPrepared", "    function previewText") +
		newTeamJSFunction(t, pageJS, "previewText", "    function showPrepared") +
		newTeamJSFunction(t, pageJS, "showPrepared", "    function receiveTeam") +
		newTeamJSFunction(t, pageJS, "saveAttempt", "    function clearAttempt") + `
function node() { return {children:[],hidden:true,textContent:"",replaceChildren:function(){this.children=[];},appendChild:function(child){this.children.push(child);}}; }
var nodes={},calls=[];
var page={dataset:{writeToken:"fixture-writer"},querySelector:function(selector){ if (!nodes[selector]) nodes[selector]=node(); return nodes[selector]; }};
var document={createElement:function(){return node();}};
var prepared=null,store={working:null,attempts:[]};
function readStore() { return store; }
function writeStore(working,attempts) { store={working:working,attempts:attempts}; }
function draft() { return value; }
var value={name:"mixed",repository:"example",mission:"Read.",launcher:"ghostty",seats:[{type:"lead",harness:"claude",model:"claude-opus-5-5"}]};
var serverPreview={version:1,action_id:` + strconv.Quote(actionID) + `,request:"",previewed_at:"2026-12-20T00:00:00Z",expires_at:"2026-12-20T00:15:00Z",
  confirmation_digest:"dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd",project_root:"/srv/server-only",launcher:"ghostty",
  outcome:"action_required",reason:"Review exact provider facts.",trust_token:"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
  trust_question:"Confirm the exact prepared command.",passkey_required:true,
  seats:[{type:"lead",handle:"mixed-lead",harness:"claude",model:"claude-opus-5-5",executable:"/usr/bin/claude",
    executable_identity:"{\"sha256\":\"fixture\"}",argv:["/usr/bin/claude","--model","claude-opus-5-5"],cwd:"/srv/server-only",env_overlay_keys:["AMQ_SEAT_STATUS","AMQ_SESSION"]}]};
serverPreview.request=signature(value);
function fetch(path,options) {
  calls.push({path:path,body:JSON.parse(options.body)});
  if (calls.length === 1) return Promise.resolve({ok:true,status:200,json:async function(){return {action_id:serverPreview.action_id,payload:serverPreview};}});
  return Promise.resolve({ok:true,status:200,json:async function(){return {action_id:serverPreview.action_id,id:"message-one"};}});
}
(async function(){
  var previewOutcome=await requestPreview(value);
  if (!showPrepared(value,previewOutcome.reply)) throw new Error("server Preview was rejected");
  if (nodes["[data-new-team-preview]"].hidden) throw new Error("Preview panel stayed hidden");
  var shown=JSON.stringify(nodes);
  if (!shown.includes("/usr/bin/claude --model claude-opus-5-5") || !shown.includes("/srv/server-only")) throw new Error("server facts were not rendered: "+shown);
  for (const expected of ["action_required","Review exact provider facts.","AMQ_SEAT_STATUS","AMQ_SESSION","Executable identity"]) {
    if (!shown.includes(expected)) throw new Error("server trust fact missing: "+expected+" in "+shown);
  }
  if (store.attempts.length !== 1 || "preview" in store.attempts[0] || JSON.stringify(store).includes("/srv/server-only")) {
    throw new Error("Preview secrets or paths entered draft storage: "+JSON.stringify(store));
  }
  value.mission="Changed";
  if (startPayload(value) !== null) throw new Error("edited form reused the confirmation");
  value.mission="Read.";
  var started=await requestStart(value);
  if (!started.ok || calls.length !== 2) throw new Error("Preview did not lead to one Start");
  console.log(JSON.stringify(calls));
})().catch(function(error){throw error;});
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

func TestNewTeamStartHoverPreservesContrast(t *testing.T) {
	if !strings.Contains(pageCSS, ".newteam-start:not(:disabled):hover, .newteam-start:not(:disabled):active { border-color: var(--ink); background: var(--ink); color: var(--page); }") {
		t.Fatal("Start hover does not preserve its contrasting colors")
	}
}
