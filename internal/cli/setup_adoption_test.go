package cli

import (
	"slices"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestSetupSeatFieldsIncludesNativeAdoption(t *testing.T) {
	const nativeID = "11111111-1111-4111-8111-111111111111"
	fields := setupSeatFields(launch.ProjectAgentConfig{AdoptConversation: nativeID})
	if !slices.Contains(fields, "adopt_conversation "+nativeID) {
		t.Fatalf("setup preview fields omit native adoption: %v", fields)
	}
}
