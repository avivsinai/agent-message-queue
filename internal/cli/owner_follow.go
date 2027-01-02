package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/ownerask"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func runOwnerFollow(args []string) error {
	fs := flag.NewFlagSet("owner follow", flag.ContinueOnError)
	common := addCommonFlags(fs)
	subject := fs.String("subject", "", "Promise text; the calling agent owes the result")
	usage := usageWithFlags(fs, "amq owner follow [--json] [<request id> | --subject <text>]",
		"With no id or subject, list follows. Following an open request again is idempotent, including after replacement.",
		"Only an agent may create a subject promise. The follow is a passive pinned status to user; its target is not in refs.")
	flagArgs, positionals := splitInstructionArgs(fs, args)
	if handled, err := parseFlagsAllowPositionals(fs, flagArgs, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	if err := requireMe(common.Me); err != nil {
		return err
	}
	if len(positionals) > 1 || len(positionals) == 1 && strings.TrimSpace(*subject) != "" {
		return UsageError("owner follow takes one request id or --subject, not both")
	}
	base, err := sessionBaseRoot(common.Root)
	if err != nil {
		return err
	}
	found, err := ownerProjectFollows(base)
	if err != nil {
		return err
	}
	if len(positionals) == 0 && strings.TrimSpace(*subject) == "" {
		return printOwnerFollows(found.Follows, common.JSON)
	}
	if common.Me == reservedHumanHandle {
		if err := guardOwnerProofWrite(common.Root, common.Me); err != nil {
			return err
		}
	}
	context := map[string]any{"for": "user"}
	messageSubject := "Tell me when done"
	body := ""
	if text := strings.TrimSpace(*subject); text != "" {
		if common.Me == reservedHumanHandle {
			return UsageError("only an agent may create a subject promise")
		}
		context["subject"] = text
		messageSubject = text
		body = text
	} else {
		target := positionals[0]
		if live := liveOwnerFollow(found.Follows, target); live != nil {
			return printOwnerFollow(*live, common.JSON)
		}
		requestIndex := slices.IndexFunc(found.Entries, func(entry thread.Entry) bool {
			return entry.ID == target && slices.Contains(thread.OpenerKinds, entry.Kind)
		})
		if requestIndex < 0 {
			return NotFoundError("no request has id %s; amq owner follow lists existing follows", target)
		}
		request := found.Entries[requestIndex]
		requestBody, requestRead := "", false
		for _, copy := range request.Occurrences {
			if copy.Agent != request.From || copy.Dir != fsq.MailboxOutboxSent {
				continue
			}
			message, err := format.ReadMessageFile(copy.Path)
			if err != nil {
				return fmt.Errorf("read followed request %s: %w", target, err)
			}
			requestBody = message.Body
			requestRead = true
			break
		}
		if !requestRead {
			return fmt.Errorf("followed request %s has no writer-owned sent copy", target)
		}
		context["target"] = target
		context["request_subject"] = request.Subject
		context["request_body"] = requestBody
		if len(request.To) == 1 {
			context["request_agent"] = request.To[0]
		}
		body = "Follow request " + target
	}
	return sendOwnerFollowRecord(common.Root, common.Me, messageSubject, body, "follow/", context, common.JSON)
}

func runOwnerUnfollow(args []string) error {
	fs := flag.NewFlagSet("owner unfollow", flag.ContinueOnError)
	common := addCommonFlags(fs)
	stop := fs.Bool("stop", false, "Stop without naming a result; works in every state")
	usage := usageWithFlags(fs, "amq owner unfollow [--stop] [--json] <follow id>",
		"Without --stop, end a follow whose proved result is on the screen. Only the project-less owner user may write an end.",
		"An already ended follow is left unchanged. Stop also works when the state is cannot_tell.",
		"The end is written and proved in the follow writer's queue root.")
	flagArgs, positionals := splitInstructionArgs(fs, args)
	if handled, err := parseFlagsAllowPositionals(fs, flagArgs, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	if err := requireMe(common.Me); err != nil {
		return err
	}
	if len(positionals) != 1 {
		return UsageError("owner unfollow takes exactly one follow id")
	}
	if common.Me != reservedHumanHandle {
		return UsageError("only the project-less owner user may end a follow")
	}
	if err := guardOwnerProofWrite(common.Root, common.Me); err != nil {
		return err
	}
	base, err := sessionBaseRoot(common.Root)
	if err != nil {
		return err
	}
	if absPath(resolveRoot(common.Root)) != base {
		return UsageError("only the project-less owner user may end a follow")
	}
	found, err := ownerProjectFollows(base)
	if err != nil {
		return err
	}
	var follow *thread.Follow
	for i := range found.Follows {
		if found.Follows[i].Record.ID == positionals[0] {
			follow = &found.Follows[i]
			break
		}
	}
	if follow == nil {
		return NotFoundError("no follow has id %s; amq owner follow lists follows", positionals[0])
	}
	if follow.State == thread.FollowEnded {
		return printOwnerFollow(*follow, common.JSON)
	}
	context := map[string]any{"end": follow.Record.ID}
	body := "Got it"
	if *stop {
		body = "Stop"
	} else {
		if follow.State != thread.FollowResult || follow.Result == nil {
			return UsageError("follow %s has no proved result; use --stop to end it without one", follow.Record.ID)
		}
		context["result"] = follow.Result.ID
	}
	recipient := reservedHumanHandle
	if object, _ := follow.Record.Context["follow"].(map[string]any); object["subject"] != nil {
		recipient = follow.Record.From
	}
	writer := thread.FollowWriterSentMailbox(follow.Record)
	if follow.Session != "" {
		writer.Session = follow.Session
	}
	if writer.Session != "" {
		roots, err := thread.ProjectRoots(base)
		if err != nil {
			return err
		}
		matched := false
		for _, root := range roots {
			if root.Session == writer.Session {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("follow %s writer session %q is not in this project", follow.Record.ID, writer.Session)
		}
	}
	return sendOwnerFollowRecordFrom(base, writer.Session, common.Me, recipient, "Follow ended", body, follow.Record.Thread, context, common.JSON)
}

type ownerReadError struct {
	Session string `json:"session,omitempty"`
	Agent   string `json:"agent,omitempty"`
	Reason  string `json:"reason"`
}

// readOwnerFollows adds the follow facts to thread open's existing owner
// scan. Coverage names only evidence that could change a follow, not every
// unrelated skipped message in the obligation reduction.
func readOwnerFollows(base string, roots []thread.ScanRoot, entries []thread.Entry, skipped []thread.Skipped, reduction *thread.Reduction) ([]thread.Follow, bool, []ownerReadError) {
	skipped = append(slices.Clone(skipped), unreadSessionFolders(base)...)
	follows, coverage := ownerask.FollowsFromScan(roots, entries, skipped, reduction)
	var readErrors []ownerReadError
	for i := range follows {
		result := follows[i].Result
		if result == nil || result.Body != "" {
			continue
		}
		expected := *result
		expected.Occurrences = nil
		read := false
		for _, copy := range result.Occurrences {
			if copy.Agent != result.From || copy.Dir != fsq.MailboxOutboxSent {
				continue
			}
			message, err := format.ReadMessageFile(copy.Path)
			if err != nil || !reflect.DeepEqual(thread.EntryFromHeader(message.Header), expected) {
				follows[i].State = thread.FollowCannotTell
				follows[i].Result = nil
				follows[i].Reason = "result evidence could not be read"
				readErrors = append(readErrors, ownerReadError{Session: copy.Session, Agent: result.From, Reason: "decisive result evidence could not be read"})
				break
			}
			result.Body = message.Body
			read = true
			break
		}
		if !read && follows[i].Result != nil {
			follows[i].State = thread.FollowCannotTell
			follows[i].Result = nil
			follows[i].Reason = "result evidence could not be read"
			readErrors = append(readErrors, ownerReadError{Session: follows[i].Session, Agent: result.From, Reason: "decisive result evidence could not be read"})
		}
	}
	for _, mailbox := range coverage.Mailboxes {
		readErrors = append(readErrors, ownerReadError{Session: mailbox.Session, Agent: mailbox.Agent, Reason: "follow evidence in this mailbox could not be read"})
	}
	for range coverage.Files {
		readErrors = append(readErrors, ownerReadError{Reason: "decisive follow evidence could not be read"})
	}
	slices.SortFunc(readErrors, func(a, b ownerReadError) int {
		return strings.Compare(a.Session+"\x00"+a.Agent+"\x00"+a.Reason, b.Session+"\x00"+b.Agent+"\x00"+b.Reason)
	})
	readErrors = slices.Compact(readErrors)
	return follows, len(readErrors) == 0, readErrors
}

func ownerProjectFollows(base string) (ownerask.Result, error) {
	roots, err := thread.ProjectRoots(base)
	if err != nil {
		return ownerask.Result{}, err
	}
	found := ownerask.Open(roots, time.Time{}, nil)
	return found.WithAdditionalSkipped(unreadSessionFolders(base)), nil
}

func liveOwnerFollow(follows []thread.Follow, target string) *thread.Follow {
	for i := range follows {
		follow := &follows[i]
		if follow.State == thread.FollowEnded {
			continue
		}
		if follow.Target == target || followOriginalTarget(follow.Record) == target {
			return follow
		}
	}
	return nil
}

func followOriginalTarget(entry thread.Entry) string {
	object, _ := entry.Context["follow"].(map[string]any)
	target, _ := object["target"].(string)
	return target
}

func sendOwnerFollowRecord(root, me, subject, body, threadPrefix string, follow map[string]any, jsonOutput bool) error {
	return sendOwnerFollowRecordTo(root, me, reservedHumanHandle, subject, body, threadPrefix, follow, jsonOutput)
}

func sendOwnerFollowRecordTo(root, me, recipient, subject, body, threadPrefix string, follow map[string]any, jsonOutput bool) error {
	return sendOwnerFollowRecordFrom(root, "", me, recipient, subject, body, threadPrefix, follow, jsonOutput)
}

// sendOwnerFollowRecordFrom keeps the base-root pin and names both ends of a
// same-session write explicitly. The send resolver, not a second pin bypass,
// selects the writer's queue root and its owner sent copy.
func sendOwnerFollowRecordFrom(base, session, me, recipient, subject, body, threadPrefix string, follow map[string]any, jsonOutput bool) error {
	nonce, err := format.NewMessageID(time.Now())
	if err != nil {
		return err
	}
	threadID := threadPrefix
	if threadID == "" || strings.HasSuffix(threadID, "/") {
		threadID += nonce
	}
	encoded, err := json.Marshal(map[string]any{"follow": follow})
	if err != nil {
		return err
	}
	args := []string{"--root", base, "--me", me, "--to", recipient,
		"--thread", threadID, "--kind", string(format.KindStatus), "--notify", string(format.NotifyPassive),
		"--labels", "pinned", "--subject", subject, "--body", body, "--context", string(encoded)}
	if session != "" {
		args = append(args, "--from-session", session, "--session", session)
	}
	if me == reservedHumanHandle {
		args = append(args, "--allow-self")
	}
	if jsonOutput {
		args = append(args, "--json")
	}
	return runSend(args)
}

func printOwnerFollows(follows []thread.Follow, jsonOutput bool) error {
	if jsonOutput {
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"follows": follows})
	}
	for _, follow := range follows {
		if err := printOwnerFollow(follow, false); err != nil {
			return err
		}
	}
	return nil
}

func printOwnerFollow(follow thread.Follow, jsonOutput bool) error {
	if jsonOutput {
		return json.NewEncoder(os.Stdout).Encode(follow)
	}
	target := follow.Target
	if target == "" {
		target, _ = follow.Record.Context["follow"].(map[string]any)["subject"].(string)
	}
	_, err := fmt.Fprintf(os.Stdout, "%s\t%s\t%s\t%s\n", follow.Record.ID, follow.State, target, follow.Title())
	return err
}
