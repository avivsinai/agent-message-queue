package cli

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func runThread(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "open":
			return runThreadOpen(args[1:])
		case "list":
			return runThreadList(args[1:])
		case "settle":
			return runThreadSettle(args[1:])
		}
	}
	fs := flag.NewFlagSet("thread", flag.ContinueOnError)
	common := addCommonFlags(fs)
	idFlag := fs.String("id", "", "Thread id")
	messageIDs := fs.String("message-ids", "", "Comma-separated exact message IDs; read only these messages")
	agentsFlag := fs.String("agents", "", "Comma-separated agent handles (optional)")
	includeBody := fs.Bool("include-body", false, "Include body in output")
	limitFlag := fs.Int("limit", 0, "Limit number of messages (0 = no limit)")

	usage := usageWithSubcommands(usageWithFlags(fs, "amq thread --id <thread_id> [options]"), findCommand("thread"))
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	threadID := strings.TrimSpace(*idFlag)
	if threadID == "" {
		return UsageError("--id is required")
	}
	if *limitFlag < 0 {
		return UsageError("--limit must be >= 0")
	}
	var namedIDs []string
	if flagWasVisited(fs, "message-ids") {
		for _, id := range strings.Split(*messageIDs, ",") {
			if id == "" || strings.TrimSpace(id) != id {
				return UsageError("--message-ids requires nonempty exact message IDs")
			}
			if err := fsq.ValidateMessageFilename(id + ".md"); err != nil {
				return UsageError("--message-ids: %v", err)
			}
			namedIDs = append(namedIDs, id)
		}
	}
	root := resolveRoot(common.Root)

	agents, err := parseHandles(*agentsFlag)
	if err != nil {
		return UsageError("--agents: %v", err)
	}
	if len(agents) == 0 {
		cfg, cfgErr := config.LoadConfig(filepath.Join(root, "meta", "config.json"))
		if cfgErr == nil {
			agents, err = parseHandles(strings.Join(cfg.Agents, ","))
			if err != nil {
				return err
			}
		} else {
			if common.Strict {
				return cfgErr
			}
			var listErr error
			agents, listErr = fsq.ListAgents(root)
			if listErr != nil {
				return fmt.Errorf("list agents: %w", listErr)
			}
		}
	}
	if len(agents) == 0 {
		return fmt.Errorf("no agents found; provide --agents")
	}

	var entries []thread.Entry
	if namedIDs != nil {
		entries, err = thread.CollectNamed(root, threadID, agents, namedIDs, *includeBody)
	} else {
		entries, err = thread.Collect(root, threadID, agents, *includeBody, func(path string, parseErr error) error {
			return writeStderr("warning: skipping corrupt message %s: %v\n", filepath.Base(path), parseErr)
		})
	}
	if err != nil {
		return err
	}
	if *limitFlag > 0 && len(entries) > *limitFlag {
		entries = entries[len(entries)-*limitFlag:]
	}

	if common.JSON {
		return writeJSON(os.Stdout, entries)
	}

	for _, entry := range entries {
		subject := entry.Subject
		if subject == "" {
			subject = "(no subject)"
		}
		// The plain collection has no occurrence metadata. Presentation of
		// this decision uses the same verified sender rule as reduction.
		entry.Occurrences = []thread.Occurrence{{Agent: entry.From, Dir: fsq.MailboxOutboxSent}}
		if withdrawal, ok := thread.OwnerWithdrawalFrom(&entry); ok {
			subject = "withdrawn by owner for " + withdrawal.Requester + ": " + withdrawal.Reason
		}
		if err := writeStdout("%s  %s  %s\n", entry.Created, entry.From, subject); err != nil {
			return err
		}
		if entry.ContextError != "" {
			if err := writeStdoutLine(format.ContextKeyRepeatsSentence(entry.ContextError)); err != nil {
				return err
			}
		}
		if *includeBody {
			if err := writeStdoutLine(entry.Body); err != nil {
				return err
			}
			if err := writeStdoutLine("---"); err != nil {
				return err
			}
		}
	}
	return nil
}
