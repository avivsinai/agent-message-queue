package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/commanddial"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapworktree"
)

// Status reads evidence. Recover replays durable operations; abort acts only before grant.
func zapRunInspection(op string, args []string, jsonOut bool) int {
	fs := flag.NewFlagSet(op, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	root := zapRootFlag(fs)
	var tx string
	var slotName string
	var settle bool
	if op == "recover" {
		fs.StringVar(&slotName, "slot", "", "registered environment whose root receives the recovery")
	}
	if op == "abort" {
		// Accept the documented trailing flag as well as ordinary flag order.
		if len(args) > 0 && args[len(args)-1] == "--settle-local" {
			settle = true
			args = args[:len(args)-1]
		}
		fs.BoolVar(&settle, "settle-local", settle, "settle a pre-grant source abort locally")
	}
	usage := fmt.Errorf("expected %s --root R TX", op)
	if op == "recover" {
		usage = fmt.Errorf("expected recover --root R TX or recover --slot ENV TX")
	}
	wantArgs := 1
	if op == "status" {
		wantArgs = 0
		usage = fmt.Errorf("expected status --root R [--tx TX]")
		fs.Func("tx", "transaction ID", func(value string) error {
			if tx != "" || value == "" {
				return usage
			}
			tx = value
			return nil
		})
	}
	if fs.Parse(args) != nil || fs.NArg() != wantArgs || (*root == "") == (slotName == "") {
		return reportRootError(usage, exitcode.ExitUsage, jsonOut)
	}
	if *root == "" {
		slot, err := zapslot.Load(slotName)
		if errors.Is(err, os.ErrNotExist) {
			err = fmt.Errorf("project %s is not registered on this computer, or its folder is gone. To see the registered projects, run amq-zap slot list", slotName)
		}
		if err != nil {
			return reportRootError(err, exitcode.ExitActionRequired, jsonOut)
		}
		*root = slot.Root
	}
	if op != "status" {
		tx = fs.Arg(0)
		// The slot and the journal hold the canonical path. A folder that is
		// not a slot keeps its own refusal below.
		if _, m, err := zapgate.Status(*root); err == nil {
			*root = m.RootPath
		}
	} else if tx == "" {
		return zapRunStatus(*root, jsonOut)
	}
	if !zaptx.ValidTx(tx) {
		return reportRootError(fmt.Errorf("TX must be 32 lowercase hexadecimal digits"), exitcode.ExitUsage, jsonOut)
	}
	if settle {
		return runLocalAbort(*root, tx, jsonOut)
	}
	view, err := zaptx.Read(*root, tx)
	if op != "status" && (errors.Is(err, zaptx.ErrUnknown) || err == nil && view.Pull && view.Role == zaptx.Destination) {
		if err := recoverPull(zapCommandContext(), *root, tx, op == "abort"); err != nil {
			return reportRootError(err, exitcode.ExitActionRequired, jsonOut)
		}
		view, err = zaptx.Read(*root, tx)
		if err != nil {
			return reportRootError(err, exitcode.ExitActionRequired, jsonOut)
		}
		return zapPrintTransaction(view, jsonOut)
	}
	if err != nil {
		return reportRootError(err, exitcode.ExitActionRequired, jsonOut)
	}
	if op == "status" {
		return zapPrintTransaction(view, jsonOut)
	}
	if op == "recover" && view.PullCaller != "" {
		evidence, evidenceErr := zaptx.ReadSourceEvidence(*root, tx)
		if evidenceErr != nil {
			return reportRootError(evidenceErr, exitcode.ExitActionRequired, jsonOut)
		}
		return reportRootError(pullCallerRemedy(evidence.Begin.Env, view), exitcode.ExitActionRequired, jsonOut)
	}
	if view.Next == "inspect" && op != "recover" {
		return reportRootError(zaptx.ErrJournal, exitcode.ExitActionRequired, jsonOut)
	}
	if op == "recover" {
		if isSourceRecoveryPhase(view) {
			view, err = recoverSource(zapCommandContext(), *root, tx)
		} else if view.Role == zaptx.Source {
			err = errSourcePreGrantRecovery(*root, tx)
		} else {
			err = zaptx.Activate(zapCommandContext(), *root, tx, zaptx.ActivationOptions{InstallWorktrees: zapworktree.InstallWorktrees})
		}
		if err != nil {
			code := exitcode.ExitActionRequired
			if errors.Is(err, context.DeadlineExceeded) || commanddial.IsIdleTimeout(err) {
				code = exitcode.ExitTimeout
			}
			return reportRootError(err, code, jsonOut)
		}
		view, err = zaptx.Read(*root, tx)
		if err != nil {
			return reportRootError(err, exitcode.ExitActionRequired, jsonOut)
		}
		if jsonOut {
			return zapPrintJSON(view)
		}
		fmt.Printf("recovered %s phase %s epoch %d\n", tx, view.Phase, view.Epoch)
		return 0
	}
	if op == "abort" {
		if !view.CanAbort() {
			return reportRootError(fmt.Errorf("abort refused for %s in phase %s. To see the next step, run amq-zap status --root %s --tx %s", tx, view.Phase, hookfile.ShellQuote(*root), tx), exitcode.ExitActionRequired, jsonOut)
		}
		if err := abortSource(zapCommandContext(), *root, tx); err != nil {
			return reportRootError(err, exitcode.ExitActionRequired, jsonOut)
		}
		view, err = zaptx.Read(*root, tx)
		if err != nil {
			return reportRootError(err, exitcode.ExitActionRequired, jsonOut)
		}
		if jsonOut {
			return zapPrintJSON(view)
		}
		fmt.Printf("aborted %s; source admission reopened\n", tx)
		return 0
	}
	return reportRootError(usage, exitcode.ExitUsage, jsonOut)
}

func zapPrintTransaction(view zaptx.View, jsonOut bool) int {
	if jsonOut {
		return zapPrintJSON(struct {
			zaptx.View
			CanAbort bool `json:"can_abort"`
			ReadOnly bool `json:"read_only"`
		}{view, view.CanAbort(), true})
	}
	fmt.Printf("tx %s role %s phase %s epoch %d gate %s", view.Tx, view.Role, view.Phase, view.Epoch, view.Gate)
	if view.Digest != "" {
		fmt.Printf(" digest %s", view.Digest)
	}
	if view.PullCaller != "" {
		fmt.Printf(" caller %s", view.PullCaller)
	}
	fmt.Printf(" can_abort %t next %s\n", view.CanAbort(), view.Next)
	return 0
}
