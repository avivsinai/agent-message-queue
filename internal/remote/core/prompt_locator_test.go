package core_test

import (
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/remote/core"
)

func TestNativePromptLocatorRequiresExactAttachment(t *testing.T) {
	rt := newPromptRuntime()
	fixture := newGrantFixture(t, rt)
	valid := core.PromptReport{TargetID: "fake", Instance: rt.PromptInstance(),
		Prompt: core.Prompt{NativeSession: rt.NativeSessionID(), Mode: "default"}}
	cases := []struct {
		name string
		req  core.PromptReport
		want bool
	}{
		{name: "exact live attachment", req: valid, want: true},
		{name: "wrong native session", req: core.PromptReport{TargetID: "fake", Instance: rt.PromptInstance(), Prompt: core.Prompt{NativeSession: "other", Mode: "default"}}},
		{name: "wrong attachment instance", req: core.PromptReport{TargetID: "fake", Instance: "other", Prompt: valid.Prompt}},
		{name: "unknown target never falls back", req: core.PromptReport{TargetID: "other", Instance: rt.PromptInstance(), Prompt: valid.Prompt}},
		{name: "missing native session", req: core.PromptReport{TargetID: "fake", Instance: rt.PromptInstance()}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if got := fixture.ep.NativePromptLocatorValid(test.req); got != test.want {
				t.Fatalf("native prompt locator = %v, want %v", got, test.want)
			}
		})
	}
}
