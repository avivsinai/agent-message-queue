package board

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFolderBrowserUsesRegisteredLiveRoute(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	live := &Live{WriteToken: "write-token"}
	req := httptest.NewRequest(http.MethodGet, "http://localhost:1234/read/folders?path=~", nil)
	req.Header.Set("X-AMQ-Write-Token", "write-token")
	out := httptest.NewRecorder()
	live.Handler("read", "localhost:1234").ServeHTTP(out, req)
	if out.Code != http.StatusOK || !strings.Contains(out.Body.String(), `"folders":[]`) {
		t.Fatalf("routed folder response = %d %s", out.Code, out.Body.String())
	}
}

func TestNewTeamFolderRenderingAndPrefixRequests(t *testing.T) {
	blocks := pageScriptBlock(t, "    function folderShellPart", "    function renderLead") +
		pageScriptBlock(t, "    function filterFolders", "    function renderFolderBrowser") +
		pageScriptBlock(t, "    async function loadFolders", "    function closeFolderBrowser")
	harness := `
const vm = require("vm");
function node(tag) { return {tag, children:[], dataset:{}, textContent:"", value:"", hidden:false, disabled:false, appendChild(child){this.children.push(child);}, replaceChildren(){this.children=[];}, setAttribute(){}}; }
const list=node("div"), search=node("input"), none=node("p"), guidance=node("div"), command=node("textarea"), error=node("p");
const page={dataset:{writeToken:"token"},querySelector(selector){return {"[data-folder-recent]":list,"[data-folder-search]":search,"[data-folder-none]":none,"[data-folder-guidance]":guidance,"[data-folder-root-command]":command,"[data-folder-error]":error}[selector];},querySelectorAll(){return list.children;}};
const context={console,document:{createElement:node},page,config:{repositories:[{name:"configured",harness:"codex",models:[{alias:"fast",id:"configured-model"}]}]},repository(name){return [{name:"configured"}].find(repo=>repo.name===name);},repoField:{value:"configured"},pending:false,pendingChoice:null,folderRecent:[],folderRequest:0,encodeURIComponent};
context.folderState={path:"~",parent:"",folders:[],selection:"",truncated:false};
context.folderError=function(text){error.textContent=text;};
vm.createContext(context); vm.runInContext(SOURCE, context);
context.renderRecent([{name:"configured",path:"~/configured",why:"Configured",git:true},{name:"<img src=x>",path:"~/a <b>",why:"Recent team"}]);
if (list.children.length !== 2 || list.children[0].children[0].dataset.newTeamRepository !== "configured") throw new Error("configured folder did not select its alias");
if (list.children[1].children[1].textContent !== "<img src=x>" || list.children[1].children[0].dataset.folderCustom !== "~/a <b>") throw new Error("folder name was not rendered as text");
context.showFolderGuidance("", "~/a <b>");
if (guidance.hidden || command.value !== "amq-board team roots add ~/'a <b>' --name my-repo --harness codex --launcher tmux --model fast=configured-model --default-coder fast") throw new Error("unconfigured folder guidance is wrong: "+command.value);
let recentCalls=0, request=null;
context.renderRecent=function(){recentCalls++;};
context.renderFolderBrowser=function(preserve){if (!preserve) throw new Error("prefix completion replaced the typed path");};
context.fetch=async function(url, options){request={url,options};return {ok:true,async json(){return {path:"~/code",parent:"~",folders:[{name:"store",path:"~/code/store",git:true}],repositories:[],truncated:true};}};};
(async function(){
  await context.loadFolders("~/code", "sto", true);
  if (recentCalls !== 0 || request.url !== "folders?path=~%2Fcode&prefix=sto" || request.options.headers["X-AMQ-Write-Token"] !== "token") throw new Error("prefix request rebuilt recents or lost authority");
  if (context.folderState.folders.length !== 1 || !context.folderState.truncated) throw new Error("folder result or truncation was lost");
})().catch(error=>{throw error;});
`
	runPageScript(t, harness, blocks)
}
