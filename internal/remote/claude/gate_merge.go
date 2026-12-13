package claude

import "github.com/avivsinai/agent-message-queue/internal/actiongate"

// pullRequestApprovalText adds typed merge facts to the owner-visible text.
// Authorization still uses the action fingerprint, never this display string.
func pullRequestApprovalText(text string, request actiongate.Request) string {
	if request.PullRequestHead == "" {
		return text
	}
	target := "current PR"
	if request.PullRequestTarget != "" {
		target = "PR " + request.PullRequestTarget
		numeric := true
		for _, char := range request.PullRequestTarget {
			if char < '0' || char > '9' {
				numeric = false
				break
			}
		}
		if numeric {
			target = "PR #" + request.PullRequestTarget
		}
	}
	if request.PullRequestRepo != "" {
		target += " (" + request.PullRequestRepo + ")"
	}
	return text + "\n" + target + " head: " + request.PullRequestHead
}
