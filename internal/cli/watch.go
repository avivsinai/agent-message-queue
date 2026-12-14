package cli

import (
	"context"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/fsnotify/fsnotify"
)

type watchResult struct {
	Event    string    `json:"event"`
	Messages []msgInfo `json:"messages,omitempty"`
}

type msgInfo struct {
	ID           string   `json:"id"`
	From         string   `json:"from"`
	Subject      string   `json:"subject"`
	Thread       string   `json:"thread"`
	Created      string   `json:"created"`
	Path         string   `json:"path"`
	Priority     string   `json:"priority,omitempty"`
	Kind         string   `json:"kind,omitempty"`
	Labels       []string `json:"labels,omitempty"`
	FromProject  string   `json:"from_project,omitempty"`
	ReplyProject string   `json:"reply_project,omitempty"`
	ParseError   string   `json:"parse_error,omitempty"`
}

var watchIdleForTest func()

func runWatch(args []string) error {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	common := addCommonFlags(fs)
	timeoutFlag := fs.Duration("timeout", 60*time.Second, "Maximum time to wait for messages (0 = wait forever)")
	pollFlag := fs.Bool("poll", false, "Use polling fallback instead of fsnotify (for network filesystems)")
	sessionFlag := fs.String("session", "", "Target session under the resolved base root")
	ignoreSessionPinFlag := fs.Bool("ignore-session-pin", false, "With explicit --root, ignore a conflicting AM_SESSION pin")

	usage := usageWithFlags(fs, "amq watch --me <agent> [--session <name>] [options]")
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	if *timeoutFlag < 0 {
		return UsageError("--timeout must be >= 0")
	}
	if err := requireMe(common.Me); err != nil {
		return err
	}
	me, err := normalizeHandle(common.Me)
	if err != nil {
		return UsageError("--me: %v", err)
	}
	common.Me = me

	root, routed, err := resolveMailboxRoot(common, *sessionFlag)
	if err != nil {
		return err
	}
	if err := validatePinOverride(common, *ignoreSessionPinFlag, routed); err != nil {
		return err
	}
	if err := guardMailboxContext("watch", root, routed, *ignoreSessionPinFlag, common.rootExplicit()); err != nil {
		return err
	}
	deliveryIdentity, err := snapshotMailboxDeliveryRoot(root, routed, *ignoreSessionPinFlag)
	if err != nil {
		return err
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, deliveryIdentity)
	if err != nil {
		return err
	}
	defer func() { _ = deliveryRoot.Close() }()
	if err := requireMailboxDeliveryRoot(deliveryRoot, root, me); err != nil {
		return err
	}

	// Validate handle against config.json
	if err := validateKnownHandlesDeliveryRoot(deliveryRoot, common.Strict, me); err != nil {
		return err
	}
	noteLiveWakeBeforeBlockingWait("watch", root, me)
	validator, err := newHeaderValidatorDeliveryRoot(deliveryRoot, common.Strict)
	if err != nil {
		return err
	}

	inboxNew := fsq.MailboxRootRelativePath(common.Me, fsq.MailboxInboxNew)
	inboxNewDisplay := deliveryRoot.DisplayPath(inboxNew)
	revalidateContext := func() error {
		if err := guardMailboxContext("watch", root, routed, *ignoreSessionPinFlag, common.rootExplicit()); err != nil {
			return err
		}
		return deliveryRoot.VerifyBase()
	}

	// Set up context with timeout
	ctx := context.Background()
	if *timeoutFlag > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *timeoutFlag)
		defer cancel()
	}

	// Watch for new messages (includes initial check after watcher setup)
	var messages []msgInfo
	var event string
	var watchErr error

	if *pollFlag {
		messages, event, watchErr = watchWithPolling(ctx, deliveryRoot, inboxNew, validator, revalidateContext)
	} else {
		messages, event, watchErr = watchWithFsnotify(ctx, deliveryRoot, inboxNew, validator, revalidateContext)
	}
	if err := revalidateContext(); err != nil {
		return err
	}

	if watchErr != nil {
		if os.IsNotExist(watchErr) {
			return NotFoundError("mailbox for %q disappeared while watching %s", common.Me, inboxNewDisplay)
		}
		if errors.Is(watchErr, context.DeadlineExceeded) {
			if err := requireMailboxDeliveryRoot(deliveryRoot, root, me); err != nil {
				return err
			}
			// Output timeout result but return a timeout exit code
			if err := outputWatchResult(common.JSON, "timeout", nil); err != nil {
				return err
			}
			return TimeoutError("watch timed out")
		}
		return watchErr
	}

	return outputWatchResult(common.JSON, event, messages)
}

func watchWithFsnotify(
	ctx context.Context,
	deliveryRoot *fsq.DeliveryRoot,
	inboxNew string,
	validator *headerValidator,
	revalidateContext func() error,
) ([]msgInfo, string, error) {
	inboxNewDisplay := deliveryRoot.DisplayPath(inboxNew)
	if err := revalidateContext(); err != nil {
		return nil, "", err
	}
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		// Fall back to polling if fsnotify fails
		return watchWithPolling(ctx, deliveryRoot, inboxNew, validator, revalidateContext)
	}
	defer func() { _ = watcher.Close() }()

	if err := watcher.Add(inboxNewDisplay); err != nil {
		return watchWithPolling(ctx, deliveryRoot, inboxNew, validator, revalidateContext)
	}

	// Check for existing messages AFTER watcher is set up to avoid race condition.
	// Any message arriving after this check will trigger a watcher event.
	if err := revalidateContext(); err != nil {
		return nil, "", err
	}
	existing, err := listNewMessages(deliveryRoot, inboxNew, validator, revalidateContext)
	if err != nil {
		return nil, "", err
	}
	if len(existing) > 0 {
		return existing, "existing", nil
	}
	if watchIdleForTest != nil {
		watchIdleForTest()
		if err := revalidateContext(); err != nil {
			return nil, "", err
		}
	}

	contextTicker := time.NewTicker(500 * time.Millisecond)
	defer contextTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil, "", ctx.Err()
		case <-contextTicker.C:
			if err := revalidateContext(); err != nil {
				return nil, "", err
			}
		case event, ok := <-watcher.Events:
			if !ok {
				return nil, "", errors.New("watcher closed")
			}
			if err := revalidateContext(); err != nil {
				return nil, "", err
			}
			if event.Op&(fsnotify.Remove|fsnotify.Rename) != 0 &&
				filepath.Clean(event.Name) == filepath.Clean(inboxNewDisplay) {
				return nil, "", os.ErrNotExist
			}
			// Only care about new files (Create or Rename into directory)
			if event.Op&(fsnotify.Create|fsnotify.Rename) != 0 {
				// Small delay to ensure file is fully written
				time.Sleep(10 * time.Millisecond)
				if err := revalidateContext(); err != nil {
					return nil, "", err
				}
				messages, err := listNewMessages(deliveryRoot, inboxNew, validator, revalidateContext)
				if err != nil {
					return nil, "", err
				}
				if len(messages) > 0 {
					return messages, "new_message", nil
				}
			}
		case err, ok := <-watcher.Errors:
			if !ok {
				return nil, "", errors.New("watcher closed")
			}
			if contextErr := revalidateContext(); contextErr != nil {
				return nil, "", contextErr
			}
			return nil, "", err
		}
	}
}

func watchWithPolling(
	ctx context.Context,
	deliveryRoot *fsq.DeliveryRoot,
	inboxNew string,
	validator *headerValidator,
	revalidateContext func() error,
) ([]msgInfo, string, error) {
	// Check for existing messages first
	if err := revalidateContext(); err != nil {
		return nil, "", err
	}
	existing, err := listNewMessages(deliveryRoot, inboxNew, validator, revalidateContext)
	if err != nil {
		return nil, "", err
	}
	if len(existing) > 0 {
		return existing, "existing", nil
	}
	if watchIdleForTest != nil {
		watchIdleForTest()
		if err := revalidateContext(); err != nil {
			return nil, "", err
		}
	}

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil, "", ctx.Err()
		case <-ticker.C:
			if err := revalidateContext(); err != nil {
				return nil, "", err
			}
			messages, err := listNewMessages(deliveryRoot, inboxNew, validator, revalidateContext)
			if err != nil {
				return nil, "", err
			}
			if len(messages) > 0 {
				return messages, "new_message", nil
			}
		}
	}
}

func listNewMessages(
	deliveryRoot *fsq.DeliveryRoot,
	inboxNew string,
	validator *headerValidator,
	revalidateContext func() error,
) ([]msgInfo, error) {
	entries, err := deliveryRoot.ReadDir(inboxNew)
	if err != nil {
		return nil, err
	}

	var messages []msgInfo
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		filename := entry.Name()
		// Skip dotfiles but process all .md files (even corrupt ones)
		if strings.HasPrefix(filename, ".") {
			continue
		}
		if !strings.HasSuffix(filename, ".md") {
			continue
		}
		if err := revalidateContext(); err != nil {
			return nil, err
		}

		path := filepath.Join(inboxNew, filename)
		displayPath := deliveryRoot.DisplayPath(path)
		baseID := strings.TrimSuffix(filename, ".md")
		file, _, openErr := deliveryRoot.OpenRegularNoFollow(path)
		if openErr != nil {
			messages = append(messages, msgInfo{
				ID:         baseID,
				Path:       displayPath,
				ParseError: openErr.Error(),
			})
			continue
		}
		header, err := format.ReadHeader(file)
		_ = file.Close()
		if err != nil {
			// Include corrupt messages so watch doesn't hang
			messages = append(messages, msgInfo{
				ID:         baseID,
				Path:       displayPath,
				ParseError: err.Error(),
			})
			continue
		}
		if err := validator.validate(header); err != nil {
			parseErr := "invalid header: " + err.Error()
			id := baseID
			if safeID, ok := safeHeaderID(header.ID); ok {
				id = safeID
			}
			messages = append(messages, msgInfo{
				ID:         id,
				Path:       displayPath,
				ParseError: parseErr,
			})
			continue
		}

		messages = append(messages, msgInfo{
			ID:           header.ID,
			From:         header.From,
			Subject:      header.Subject,
			Thread:       header.Thread,
			Created:      header.Created,
			Path:         displayPath,
			Priority:     header.Priority,
			Kind:         header.Kind,
			Labels:       header.Labels,
			FromProject:  header.FromProject,
			ReplyProject: header.ReplyProject,
		})
	}

	// Sort by creation time
	sort.Slice(messages, func(i, j int) bool {
		return messages[i].Created < messages[j].Created
	})

	return messages, nil
}

func outputWatchResult(jsonOutput bool, event string, messages []msgInfo) error {
	result := watchResult{
		Event:    event,
		Messages: messages,
	}

	if jsonOutput {
		return writeJSON(os.Stdout, result)
	}

	switch event {
	case "timeout":
		return writeStdoutLine("No new messages (timeout)")
	case "existing":
		if err := writeStdoutLine("Found existing messages:"); err != nil {
			return err
		}
	case "new_message":
		if err := writeStdoutLine("New message(s) received:"); err != nil {
			return err
		}
	}

	for _, msg := range messages {
		subject := msg.Subject
		if subject == "" {
			subject = "(no subject)"
		}
		fromDisplay := msg.From
		if msg.FromProject != "" {
			fromDisplay = msg.From + " (project: " + msg.FromProject + ")"
		}
		if err := writeStdout("  %s  %s  %s  %s\n", msg.Created, fromDisplay, msg.ID, subject); err != nil {
			return err
		}
	}

	return nil
}
