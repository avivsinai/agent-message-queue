package board

import "testing"

func TestOwnerFollowScriptRetriesTheSameAttemptAfterConnectionLoss(t *testing.T) {
	block := scriptFileBlock(t, "inbox.js", "    function showFollowActions() {", "    showMessageActions();")
	harness := `
const line = {textContent:"", focus(){this.focused=true;}, append(...parts){this.appended=parts;}};
const stop = {dataset:{actionId:"A-0123456789ab-0123456789ab",stop:"true"},disabled:false,hidden:true,
  setAttribute(k,v){this[k]=v;},removeAttribute(k){delete this[k];}};
const gotIt = {dataset:{actionId:"got-it",stop:"false"},disabled:false,hidden:true,
  setAttribute(k,v){this[k]=v;},removeAttribute(k){delete this[k];}};
const row = {dataset:{followId:"follow-1",followState:"result"},
  querySelector(selector){if(selector===".follow-action-status")return line;return null;},
  querySelectorAll(selector){return [gotIt,stop];}};
stop.closest = () => row;
const content = {querySelectorAll(){return [gotIt,stop];}};
const page = {token(){return "write-token";},validActionId(id){return id===stop.dataset.actionId;},
  newActionId(){throw new Error("retry replaced the action id");}};
let calls = 0, bodies = [];
async function fetch(url, init) {
  calls++; bodies.push(JSON.parse(init.body));
  if (calls===1) throw new Error("offline");
  return {ok:true,json:async()=>({ok:true,replayed:false,thread:"follow/follow-1"})};
}
const document = {createElement(){return {};}};
const vm = require("vm");
const context = {document, fetch, content, page};
vm.createContext(context);
vm.runInContext(SOURCE, context);
(async()=>{
  await context.showFollowActions();
  if(stop.hidden||gotIt.hidden)throw new Error("write controls stayed hidden");
  await context.endFollow(stop);
  if(calls!==1||stop.disabled||!line.textContent.includes("unconfirmed"))throw new Error("lost attempt did not stay retryable");
  if(stop.dataset.actionId!=="A-0123456789ab-0123456789ab")throw new Error("attempt id changed");
  await context.endFollow(stop);
  if(calls!==2||bodies[1].action_id!==bodies[0].action_id)throw new Error("retry did not reuse its attempt");
  if(bodies[1].action!=="owner_follow.end"||bodies[1].payload!==JSON.stringify({follow_id:"follow-1",stop:true}))throw new Error("browser supplied route or wrong payload");
  if(row.dataset.followState!=="ended"||!line.textContent.includes("Follow ended")||!line.focused)throw new Error("success did not finish accessibly");
  console.log("ok");
})().catch(error=>{console.error(error);process.exit(1);});
`
	if got := runPageScript(t, harness, block); got != "ok\n" {
		t.Fatalf("follow retry script = %q", got)
	}
}
