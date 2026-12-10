package launch

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func ghosttyConsultantPlan(consultants, coders int) Plan {
	plan := ghosttyTestPlan("", "019c5a10-75d8-7eef-8db7-5ee77f704000")
	plan.Agents = plan.Agents[:1]
	plan.Agents[0].Handle = "collab-lead"
	plan.Agents[0].Cwd = ""
	handles := make([]string, 0, consultants+coders)
	for i := 1; i <= consultants; i++ {
		handles = append(handles, fmt.Sprintf("collab-consultant-%d", i))
	}
	for i := 1; i <= coders; i++ {
		handles = append(handles, fmt.Sprintf("collab-%d", i))
	}
	for i, handle := range handles {
		plan.Agents = append(plan.Agents, AgentPlan{
			Handle: handle, Argv: []string{"/bin/sleep", "60"},
			AdapterMode: AdapterModeMint, ResumePolicy: ResumeFresh, LaunchNonce: plan.Agents[0].LaunchNonce,
			ConversationID: fmt.Sprintf("019c5a10-75d8-7eef-8db7-5ee77f704%03x", i+1),
		})
	}
	return plan
}

func TestGhosttyConsultantsUseRowFirstSplitTree(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	plan := ghosttyConsultantPlan(2, 2)
	project := t.TempDir()
	for i := range plan.Agents {
		plan.Agents[i].Cwd = project
	}
	handles := make([]string, len(plan.Agents))
	consultantNs := make([]int, 0, 2)
	for i, agent := range plan.Agents {
		handles[i] = agent.Handle
		if i > 0 && i < 3 {
			consultantNs = append(consultantNs, i)
		}
	}
	created, err := backend.Create(CreateRequest{
		ProjectRoot: project, Session: "collab", Root: tmuxTestRoot(t, handles...), Plan: plan,
		AMQPath:   writeGhosttySleepAMQ(t),
		Placement: &Placement{Target: PlacementTargetNewWindow, Layout: PlacementLayoutMain, Consultant: true, ConsultantNs: consultantNs},
	})
	if err != nil {
		t.Fatal(err)
	}
	terms := fake.windows[0].terminals
	var got []string
	for _, call := range fake.ops() {
		if call[0] == "split" {
			got = append(got, call[1]+" "+call[3])
		}
		if call[0] == "main-layout" {
			t.Fatal("consultant layout called window-wide equalize_splits")
		}
	}
	want := []string{terms[0] + " down", terms[0] + " right", terms[2] + " right", terms[1] + " right"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("split tree = %#v, want %#v", got, want)
	}
	creationToDeclaration := []int{0, 2, 3, 1, 4}
	for declaration, creation := range creationToDeclaration {
		resource := created.Binding.Resources.Resources[declaration+2]
		if resource.Agent != plan.Agents[declaration].Handle || !strings.HasSuffix(resource.OpaqueID, terms[creation]) {
			t.Errorf("declaration %d bound to wrong returned terminal: %#v", declaration, resource)
		}
	}
}
