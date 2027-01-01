package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/roster"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const (
	commandTimeout = 30 * time.Second
	maxProcesses   = 4
	maxPageOutput  = 4 << 20
	// maxOneMessage holds one message of the largest size that amq stores,
	// with each byte escaped in JSON.
	maxOneMessage = 6*format.MaxMessageSize + 1<<20
	maxStderr     = 8 << 10
	scanPage      = 1000
)

var (
	errOutputTooLarge = errors.New("the output of amq is over its limit")
	// errUncertain means that amq started and its effect is not known.
	errUncertain = errors.New("the outcome of amq is not known")
)

// refusal is an answer that the hosted agent may read. Every other error stays
// in the operator's log.
type refusal string

func (r refusal) Error() string { return string(r) }

// output is what one amq command wrote before it exited with code.
type output struct {
	stdout []byte
	stderr string
	code   int
}

// failure describes a refused command for the operator's log.
func (o output) failure(command string) error {
	return fmt.Errorf("amq %s: exit %d: %.300q", command, o.code, o.stderr)
}

// runner runs one amq command. An error means that the exit code is not known.
type runner func(ctx context.Context, stdin string, maxOutput int, args ...string) (output, error)

// amqCLI maps the needs of the door to amq commands.
type amqCLI struct {
	config func() *config
	run    runner
	slots  chan struct{}
}

func (a *amqCLI) inFlightCount() int {
	if a == nil || a.slots == nil {
		return 0
	}
	return len(a.slots)
}

func newAMQ(cfg func() *config, dir string) *amqCLI {
	slots := make(chan struct{}, maxProcesses)
	run := func(ctx context.Context, stdin string, maxOutput int, args ...string) (output, error) {
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		case <-ctx.Done():
			return output{}, ctx.Err()
		}
		return runProgram(ctx, cfg(), dir, stdin, maxOutput, args...)
	}
	return &amqCLI{config: cfg, run: run, slots: slots}
}

func runProgram(ctx context.Context, cfg *config, dir, stdin string, maxOutput int, args ...string) (output, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	stdout := &limitedBuffer{max: maxOutput, onFull: cancel}
	stderr := &limitedBuffer{max: maxStderr}
	cmd := exec.CommandContext(ctx, cfg.AMQ, args...)
	cmd.Dir = dir
	// The environment is built from nothing, so no AM_ variable of the
	// operator's shell can select another queue or sender.
	cmd.Env = []string{"HOME=" + os.Getenv("HOME"), "PATH=" + cfg.Path, "AMQ_NO_UPDATE_CHECK=1"}
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		return output{}, err
	}
	err := cmd.Wait()
	out := output{stdout: stdout.buf.Bytes(), stderr: stderr.buf.String()}
	if stdout.full {
		return out, errOutputTooLarge
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.Exited() {
		out.code = exit.ExitCode()
		return out, nil
	}
	if err != nil {
		return out, fmt.Errorf("%w: %w", errUncertain, err)
	}
	return out, nil
}

// limitedBuffer keeps the first max bytes. The rest is dropped, and onFull
// stops a program whose output is useless without the rest.
type limitedBuffer struct {
	buf    bytes.Buffer
	max    int
	full   bool
	onFull func()
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	room := b.max - b.buf.Len()
	b.buf.Write(p[:min(room, len(p))])
	if len(p) > room && !b.full {
		b.full = true
		if b.onFull != nil {
			b.onFull()
		}
	}
	return len(p), nil
}

// project proves that the configured root is one base queue and returns the
// name that amq gives to its project.
func (a *amqCLI) project(ctx context.Context) (string, error) {
	root := a.config().Root
	out, err := a.run(ctx, "", maxPageOutput, "env", "--root", root, "--json")
	if err != nil {
		return "", err
	}
	if out.code != 0 {
		return "", out.failure("env")
	}
	var env struct {
		Root      string `json:"root"`
		BaseRoot  string `json:"base_root"`
		InSession bool   `json:"in_session"`
		Project   string `json:"project"`
	}
	if err := json.Unmarshal(out.stdout, &env); err != nil {
		return "", fmt.Errorf("amq env: %w", err)
	}
	if env.Root != root || env.BaseRoot != root || env.InSession {
		return "", fmt.Errorf("root %s is not the base root of an AMQ queue", root)
	}
	return env.Project, nil
}

type agent struct {
	Agent   string `json:"agent"`
	Project string `json:"project"`
	State   string `json:"state" jsonschema:"active, inactive or human"`
}

type inventory []struct {
	Scope  string `json:"scope"`
	Agents []struct {
		Handle       string        `json:"handle"`
		Kind         string        `json:"kind"`
		Active       bool          `json:"active"`
		Registration roster.Status `json:"registration_status"`
	} `json:"agents"`
}

func (a *amqCLI) inventory(ctx context.Context, me string) (inventory, error) {
	out, err := a.run(ctx, "", maxPageOutput, "who", "--root", a.config().Root, "--me", me, "--json")
	if err != nil {
		return nil, err
	}
	if out.code != 0 {
		return nil, out.failure("who")
	}
	var scopes inventory
	if err := json.Unmarshal(out.stdout, &scopes); err != nil {
		return nil, fmt.Errorf("amq who: %w", err)
	}
	return scopes, nil
}

// who lists the agents of the base queue that send accepts. A mailbox of an
// unregistered name, such as one that a misspelled name made, is not an agent.
func (a *amqCLI) who(ctx context.Context, me, project string) ([]agent, error) {
	scopes, err := a.inventory(ctx, me)
	if err != nil {
		return nil, err
	}
	agents := []agent{}
	for _, scope := range scopes {
		if scope.Scope != "base" {
			continue
		}
		for _, row := range scope.Agents {
			if row.Registration == roster.Unregistered {
				continue
			}
			state := "inactive"
			switch {
			case row.Kind == "human":
				state = "human"
			case row.Active:
				state = "active"
			}
			agents = append(agents, agent{Agent: row.Handle, Project: project, State: state})
		}
	}
	return agents, nil
}

// known reports whether the queue or one of its sessions has a mailbox name.
func (a *amqCLI) known(ctx context.Context, name string) (bool, error) {
	scopes, err := a.inventory(ctx, name)
	if err != nil {
		return false, err
	}
	for _, scope := range scopes {
		for _, row := range scope.Agents {
			if row.Handle == name {
				return true, nil
			}
		}
	}
	return false, nil
}

func (a *amqCLI) addMailbox(ctx context.Context, name string) error {
	out, err := a.run(ctx, "", maxPageOutput, "init", "--root", a.config().Root, "--agents", name, "--add")
	if err != nil {
		return err
	}
	if out.code != 0 {
		return out.failure("init")
	}
	return nil
}

// item is one waiting message as amq list prints it.
type item struct {
	ID      string   `json:"id"`
	From    string   `json:"from"`
	Subject string   `json:"subject"`
	Created string   `json:"created"`
	Kind    string   `json:"kind"`
	Labels  []string `json:"labels"`
	Body    *string  `json:"body"`
}

type page struct {
	items []item
	// limit is the page size that was used. It is smaller than the wanted one
	// when the messages are large.
	limit int
	// warning is what amq wrote when it left out a message.
	warning string
}

// list reads one page of the waiting mail and claims nothing.
func (a *amqCLI) list(ctx context.Context, me string, offset, limit int, withText bool) (page, error) {
	for {
		args := []string{"list", "--root", a.config().Root, "--me", me, "--new"}
		if withText {
			args = append(args, "--include-body")
		}
		args = append(args, "--limit", strconv.Itoa(limit))
		if withText || offset > 0 {
			args = append(args, "--offset", strconv.Itoa(offset))
		}
		args = append(args, "--json")
		maxOutput := maxPageOutput
		if limit == 1 {
			maxOutput = maxOneMessage
		}
		out, err := a.run(ctx, "", maxOutput, args...)
		if errors.Is(err, errOutputTooLarge) && limit > 1 {
			limit = max(1, limit/10)
			continue
		}
		if err != nil {
			return page{}, err
		}
		if withText && out.code == exitcode.ExitUsage {
			return page{}, errOldCLI
		}
		if out.code != 0 {
			return page{}, out.failure("list")
		}
		result := page{limit: limit}
		// For an empty mailbox amq can also write a note about other queues.
		if strings.Contains("\n"+out.stderr, "\nwarning: ") {
			result.warning = out.stderr
		}
		if err := json.Unmarshal(out.stdout, &result.items); err != nil {
			return page{}, fmt.Errorf("amq list: %w", err)
		}
		return result, nil
	}
}

var errOldCLI = errors.New("the installed amq has no list --include-body; install a newer amq release")

// waiting counts the waiting messages up to limit.
func (a *amqCLI) waiting(ctx context.Context, me string, limit int) (int, error) {
	count := 0
	for count < limit {
		p, err := a.list(ctx, me, count, limit-count, false)
		if err != nil {
			return 0, err
		}
		count += len(p.items)
		if len(p.items) < p.limit {
			break
		}
	}
	return count, nil
}

const notWaiting = refusal("not waiting: no waiting message has this id")

// find returns the one waiting message with this ID.
func (a *amqCLI) find(ctx context.Context, me, id string) (item, error) {
	var found []item
	for offset := 0; ; {
		p, err := a.list(ctx, me, offset, scanPage, false)
		if err != nil {
			return item{}, err
		}
		for _, it := range p.items {
			if it.ID == id {
				found = append(found, it)
			}
		}
		if len(p.items) < p.limit {
			break
		}
		offset += p.limit
	}
	switch len(found) {
	case 0:
		return item{}, notWaiting
	case 1:
		return found[0], nil
	}
	return item{}, refusal("more than one waiting message has this id; the operator must look at the mailbox")
}

// delivery is the public result of a sent message.
type delivery struct {
	Status    string `json:"status" jsonschema:"delivered: in the mailbox of the receiver. queued_for_exchange: waits here for the next exchange with the other machine. done: the message is closed."`
	MessageID string `json:"message_id" jsonschema:"the id of the message that was sent or closed"`
}

// queuedForExchange is the bridge state of a message that waits on this machine.
const queuedForExchange = "queued_for_exchange"

const uncertainDelivery = refusal("It is not certain that the message was sent. The door does not send it again by itself. Ask the receiver before you repeat it: a repeated call can send it a second time.")

// deliver runs one sending command. inReplyTo is empty for a new message.
func (a *amqCLI) deliver(ctx context.Context, text, inReplyTo string, args ...string) (delivery, error) {
	out, err := a.run(ctx, text, maxPageOutput, args...)
	if errors.Is(err, errUncertain) || errors.Is(err, errOutputTooLarge) {
		return delivery{}, fmt.Errorf("%w (%w)", uncertainDelivery, err)
	}
	if err != nil {
		return delivery{}, err
	}
	switch out.code {
	case exitcode.ExitSuccess:
	case exitcode.ExitUsage, exitcode.ExitNotFound:
		// amq refuses these before it writes anything.
		return delivery{}, fmt.Errorf("%w (%w)", refusal("amq refused the message, and nothing was sent. Check the receiver with who, and the kind and text."), out.failure(args[0]))
	case exitcode.ExitContextMismatch, exitcode.ExitActionRequired:
		return delivery{}, fmt.Errorf("%w (%w)", refusal("amq refused the message, and nothing was sent. Try again later. If amq still refuses, the operator must look at the queue."), out.failure(args[0]))
	default:
		return delivery{}, fmt.Errorf("%w (%w)", uncertainDelivery, out.failure(args[0]))
	}
	var sent struct {
		ID        string `json:"id"`
		InReplyTo string `json:"in_reply_to"`
		Bridge    *struct {
			State string `json:"state"`
		} `json:"bridge"`
	}
	if err := json.Unmarshal(out.stdout, &sent); err != nil || sent.ID == "" || sent.InReplyTo != inReplyTo {
		return delivery{}, fmt.Errorf("%w (amq %s printed an unexpected result)", uncertainDelivery, args[0])
	}
	d := delivery{Status: "delivered", MessageID: sent.ID}
	if sent.Bridge != nil {
		if sent.Bridge.State != queuedForExchange {
			return delivery{}, fmt.Errorf("%w (amq %s: bridge state %.40q)", uncertainDelivery, args[0], sent.Bridge.State)
		}
		d.Status = queuedForExchange
	}
	return d, nil
}

func (a *amqCLI) send(ctx context.Context, me string, in sendInput) (delivery, error) {
	args := []string{"send", "--strict", "--root", a.config().Root, "--me", me, "--to", in.To, "--kind", in.Kind, "--notify", in.Notify}
	if in.Subject != "" {
		args = append(args, "--subject", in.Subject)
	}
	sent, err := a.deliver(ctx, in.Text, "", append(args, "--body", "-", "--json")...)
	if !errors.Is(err, uncertainDelivery) || strings.ContainsAny(in.To, "/@") {
		return sent, err
	}
	// amq gives an unknown name the same exit code as a failed delivery. A name
	// that only the roster declares is not in who either, but amq delivers to it.
	agents, whoErr := a.who(ctx, me, "")
	if whoErr != nil || slices.ContainsFunc(agents, func(row agent) bool { return row.Agent == in.To }) {
		return sent, err
	}
	return delivery{}, fmt.Errorf("%w (%v)", refusal("who lists no agent with this name, and amq did not accept the message. Use who to see the names."), err)
}

func (a *amqCLI) reply(ctx context.Context, me string, to item, text string, progress bool) (delivery, error) {
	args := []string{"reply", "--root", a.config().Root, "--me", me, "--id", to.ID, "--notify", format.NotifyWake}
	if progress {
		args = append(args, "--kind", format.KindStatus)
	} else if thread.OpensObligation(to.Kind, to.Labels) {
		if _, labels := thread.ClosingReply(to.Kind); len(labels) > 0 {
			args = append(args, "--labels", strings.Join(labels, ","))
		}
	}
	return a.deliver(ctx, text, to.ID, append(args, "--body", "-", "--json")...)
}

// claim takes the message out of the waiting mail and gives the receipt.
func (a *amqCLI) claim(ctx context.Context, me, id string) error {
	out, err := a.run(ctx, "", maxOneMessage, "read", "--root", a.config().Root, "--me", me, "--id", id, "--json")
	if err != nil {
		return err
	}
	if out.code != 0 {
		return out.failure("read")
	}
	var read struct {
		Header struct {
			ID string `json:"id"`
		} `json:"header"`
	}
	if err := json.Unmarshal(out.stdout, &read); err != nil {
		return fmt.Errorf("amq read: %w", err)
	}
	if read.Header.ID != id {
		return errors.New("amq read returned another message")
	}
	return nil
}

// requireNoOpenRequest refuses a message that still asks for an answer, and a
// message that amq could not place. amq decides both.
func (a *amqCLI) requireNoOpenRequest(ctx context.Context, me, id string) error {
	out, err := a.run(ctx, "", maxOneMessage, "thread", "open", "--root", a.config().Root, "--me", me,
		"--owed-by", me, "--max-age", "0", "--json", "--json-schema", "1")
	if err != nil {
		return err
	}
	if out.code != 0 {
		return out.failure("thread open")
	}
	type byID struct {
		ID string `json:"id"`
	}
	var open struct {
		Obligations []struct {
			Opener byID `json:"opener"`
		} `json:"obligations"`
		Coverage struct {
			Skipped []struct {
				Path string `json:"path"`
			} `json:"skipped"`
			Unresolved []byID `json:"unresolved_lineage"`
			Ambiguous  []byID `json:"ambiguous"`
		} `json:"coverage"`
	}
	if err := json.Unmarshal(out.stdout, &open); err != nil {
		return fmt.Errorf("amq thread open: %w", err)
	}
	for _, obligation := range open.Obligations {
		if obligation.Opener.ID == id {
			return refusal("This message is an open request: use reply.")
		}
	}
	unplaced := slices.Contains(open.Coverage.Unresolved, byID{id}) || slices.Contains(open.Coverage.Ambiguous, byID{id})
	for _, skipped := range open.Coverage.Skipped {
		unplaced = unplaced || strings.Contains(skipped.Path, id)
	}
	if unplaced {
		return refusal("amq cannot tell which request this message belongs to: use reply to close it.")
	}
	return nil
}
