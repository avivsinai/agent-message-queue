package board

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Instruction buttons submit only the selected action, instruction, and current ID.
func TestInstructionActionPagePayload(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to exercise instruction actions")
	}
	source, err := os.ReadFile("web/page.js")
	if err != nil {
		t.Fatal(err)
	}
	start := strings.Index(string(source), "function dispatchPayload(form)")
	if start < 0 {
		t.Fatal("dispatch payload function not found")
	}
	end := strings.Index(string(source[start:]), "function dispatchSignature(payload)")
	if end < 0 {
		t.Fatal("dispatch payload function end not found")
	}
	script := string(source[start:start+end]) + `
const actions = ["instruction.done", "instruction.drop", "instruction.again"];
for (const action of actions) {
  const built = dispatchPayload({dataset:{dispatchForm:action, item:"capture-1", expect:"promote-1"}});
  if (built.error || JSON.stringify(built.payload) !== JSON.stringify({action:action, item:"capture-1", expect:"promote-1"})) {
    throw new Error(action + " payload = " + JSON.stringify(built));
  }
}
const stale = dispatchPayload({dataset:{dispatchForm:"instruction.done", item:"capture-1", expect:""}});
// The page has no refresh control; a reload renders the button again with
// its current ID.
if (stale.error !== "Reload the page before you change this instruction.") throw new Error("missing current ID says " + JSON.stringify(stale.error));
`
	cmd := exec.Command(node)
	cmd.Stdin = strings.NewReader(script)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("instruction action payload: %v: %s", err, output)
	}
}
