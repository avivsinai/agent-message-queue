package board

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// Page-selection review: the configured default must apply in JavaScript,
// while a person's saved navigation choice still wins.
func TestPageScriptNavigationDefault(t *testing.T) {
	block := pageScriptBlock(t, `  var navigation = document.getElementById("navigation");`, "\n\n  function manualCopy")
	harness := `
const vm = require("vm");
function run(configured, saved) {
  const navigation = {value:"", addEventListener(){}};
  const context = {
    document:{body:{dataset:{navigation:configured}}, getElementById(){return navigation;}},
    window:{localStorage:{getItem(){return saved;}}},
    placeSecondary(){}
  };
  vm.createContext(context);
  vm.runInContext(SOURCE, context);
  return documentMode(context);
  function documentMode(c) { return c.document.body.dataset.navigation + ":" + navigation.value; }
}
if (run("sidebar", null) !== "sidebar:sidebar") throw new Error("configured sidebar default was not applied");
if (run("sidebar", "top") !== "top:top") throw new Error("saved navigation choice did not win");
`
	runPageScript(t, harness, block)
}

// Page-selection review: a view saved before it left the page set must fall
// back to the configured landing view, not the first registered section.
func TestPageScriptHiddenSavedViewUsesLanding(t *testing.T) {
	block := pageScriptBlock(t, "  function selectView(focus) {", "\n  views.forEach(function (view) {")
	harness := `
const vm = require("vm");
const decisions = {dataset:{view:"decisions"}, hidden:false, querySelector(){return null;}};
const home = {dataset:{view:"home"}, hidden:false, querySelector(){return null;}};
const root = {attributes:{}, setAttribute(name, value){this.attributes[name]=value;}};
const context = {
  views:[decisions, home], links:[], root, current:undefined, keyboardNav:false, olderToggle:null, olderGroup:null,
  document:{body:{dataset:{defaultView:"home"}}, getElementById(){return null;}},
  window:{location:{hash:""}, sessionStorage:{getItem(){return JSON.stringify({view:"flow"});}, setItem(){}}, scrollTo(){}, setTimeout(fn){fn();}},
  saved:{view:"flow"}, hashTarget(){return null;}, filter(){}, placeSecondary(){}, save(){}, say(){}
};
vm.createContext(context);
vm.runInContext(SOURCE, context);
context.selectView(false);
if (context.current !== "home" || root.attributes["data-view"] !== "home" || home.hidden || !decisions.hidden) {
  throw new Error("hidden saved view did not select configured landing: " + context.current);
}
`
	runPageScript(t, harness, block)
}

// A narrow configured page keeps the navigation's separator at this boundary.
func TestConfiguredNarrowOwnerUsesOnlyNavigationRule(t *testing.T) {
	const rule = "@media (max-width: 959px) {\n  body:has(.sidebar-brand) .sidebar-owner { border-top: 0; }\n"
	if !strings.Contains(pageCSS, rule) {
		t.Error("configured narrow Owner footer adds a second rule beside the navigation border")
	}
}

func pageScriptBlock(t *testing.T, start, end string) string {
	t.Helper()
	data, err := os.ReadFile("web/page.js")
	if err != nil {
		t.Fatal(err)
	}
	source := string(data)
	from := strings.Index(source, start)
	if from < 0 {
		t.Fatalf("script start %q not found", start)
	}
	to := strings.Index(source[from:], end)
	if to < 0 {
		t.Fatalf("script end %q not found", end)
	}
	return source[from : from+to]
}

func runPageScript(t *testing.T, harness, block string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to exercise page navigation")
	}
	harness = strings.Replace(harness, "SOURCE", strconv.Quote(block), 1)
	cmd := exec.Command(node, "-e", harness)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("page navigation script: %v\n%s", err, out)
	}
}
