package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/chatwatch"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

const pollInterval = 3 * time.Minute

// A malformed reload cannot guess a replacement reader. A later valid config
// clears the remembered error so the next incident is visible to the operator.
func reloadRunConfig(registry chatwatch.Registry, cfg chatwatch.Config, logChanged func(string, string)) error {
	current, readErr := registry.ReadConfig()
	if readErr != nil {
		logChanged("config", "configuration reload refused; keeping the last good reader configuration: "+readErr.Error())
		return nil
	}
	logChanged("config", "")
	if !slices.Equal(current.Reader.Command, cfg.Reader.Command) ||
		current.Reader.ArchiveHost != cfg.Reader.ArchiveHost || current.Alert != cfg.Alert {
		return fmt.Errorf("%w: reader command and health recipient are identity-bound", errRestartRequired)
	}
	return nil
}

func runLoop(ctx context.Context, cc commandContext, cfg chatwatch.Config, stdout, stderr io.Writer, noUpgrade bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	release, ok, err := cc.registry.LockRun()
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("another companion already runs for this AMQ base")
	}
	defer release()
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		err := cc.client.SetIdle(stopCtx, chatwatch.Route{Root: cc.registry.BaseRoot, RootID: cc.registry.BaseRootID,
			BaseRoot: cc.registry.BaseRoot, BaseRootID: cc.registry.BaseRootID})
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "amq-chatwatch: could not mark companion idle: %v\n", err)
		}
	}()

	logger := log.New(stderr, "amq-chatwatch: self-upgrade: ", 0)
	refresh := selfupgrade.NewController(selfupgrade.Config{ProcessKey: "chat-watch", BinaryName: "amq-chatwatch",
		RunningVersion: version, StateDir: filepath.Join(cc.registry.BaseRoot, "meta"), NoSelfUpgrade: noUpgrade, Logger: logger})
	settled := false
	lastSignature := ""
	lastLog := map[string]string{}
	logChanged := func(key, text string) {
		if text == "" {
			delete(lastLog, key)
			return
		}
		if text != lastLog[key] {
			_, _ = fmt.Fprintf(stderr, "amq-chatwatch: %s\n", text)
			lastLog[key] = text
		}
	}
	if _, err := fmt.Fprintln(stdout, "amq-chatwatch: running; one pass every three minutes"); err != nil {
		return fmt.Errorf("write startup status: %w", err)
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := reloadRunConfig(cc.registry, cfg, logChanged); err != nil {
			return err
		}
		// The reader executable, archive host and recipient are restart-only.
		// records are already reloaded by Tick on every pass. A malformed
		// edit retains the last good configuration instead of guessing a new
		// target or provider identity.
		summary, tickErr := newPoller(cc, cfg).Tick(ctx)
		if tickErr != nil && !errors.Is(tickErr, context.Canceled) &&
			!errors.Is(tickErr, chatwatch.ErrPartialFailure) && !errors.Is(tickErr, chatwatch.ErrSignInRequired) &&
			!errors.Is(tickErr, chatwatch.ErrRouteUnavailable) && !errors.Is(tickErr, chatwatch.ErrHealthNotification) {
			return tickErr
		}
		signature := failuresSignature(summary)
		if signature != lastSignature && signature != "" {
			lines := []string{fmt.Sprintf("failure status changed: %d read(s), %d notice(s), %d deferred", summary.Reads, summary.Notices, summary.Skipped)}
			for _, failure := range summary.Failures {
				line := failure.Group + ": " + failure.Reason
				if failure.Detail != "" {
					line += " (" + failure.Detail + ")"
				}
				lines = append(lines, line)
			}
			logChanged("read", strings.Join(lines, "; "))
		} else if ctx.Err() == nil && signature == "" && lastSignature != "" && summary.Reads > 0 {
			logChanged("read", fmt.Sprintf("%d reader call(s) completed with no new failures; %d deferred by backoff", summary.Reads, summary.Skipped))
		}
		if summary.Alerts > 0 {
			logChanged("alerts", fmt.Sprintf("sent %d health notification(s)", summary.Alerts))
		}
		lastSignature = signature
		if ctx.Err() != nil {
			return ctx.Err()
		}
		now := time.Now()
		if !settled {
			if err := refresh.Settle(now); err != nil {
				logChanged("settle", "could not settle the previous installed-image attempt: "+err.Error())
			} else {
				settled = true
			}
		} else if decision := refresh.Check(now); decision.State == selfupgrade.StateReady {
			if err := refresh.Arm(decision.Candidate, now); err != nil {
				logChanged("arm", "could not prepare the installed-image update: "+err.Error())
			} else if err := refresh.Replace(now, os.Args, os.Environ()); err != nil {
				logChanged("replace", "installed-image update returned; continuing current process: "+err.Error())
			}
		}
		timer := time.NewTimer(pollInterval)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func failuresSignature(summary chatwatch.TickSummary) string {
	entries := make([]string, 0, len(summary.Failures))
	for _, failure := range summary.Failures {
		entries = append(entries, failure.Group+"\x00"+failure.Reason)
	}
	sort.Strings(entries)
	return strings.Join(entries, "\x01")
}
