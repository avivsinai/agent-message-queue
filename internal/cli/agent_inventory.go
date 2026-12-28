package cli

import "github.com/avivsinai/agent-message-queue/internal/inventory"

type (
	agentInventoryScope = inventory.Scope
	inventoryAgent      = inventory.Agent
)

const inventoryScopeBase = inventory.Base

func inventoryDeliveryRoot(root, base string) agentInventoryScope {
	return inventory.DeliveryRoot(root, base)
}

func inventoryProject(base string, baseDeclares bool) ([]agentInventoryScope, error) {
	return inventory.Project(base, baseDeclares)
}

func inventoryMailboxIssues(root, handle string) []string {
	return inventory.MailboxIssues(root, handle)
}

func inventoryHasHandle(agents []inventoryAgent, handle string) bool {
	for _, agent := range agents {
		if agent.Handle == handle {
			return true
		}
	}
	return false
}

const (
	mailboxStatusComplete   = "complete"
	mailboxStatusIncomplete = "incomplete"
)

func inventoryMailboxStatus(agent inventoryAgent) string {
	if len(agent.MailboxIssues) == 0 {
		return mailboxStatusComplete
	}
	return mailboxStatusIncomplete
}
