package adoption

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	remoteclaude "github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/avivsinai/agent-message-queue/internal/remote/sessionlog"
)

const (
	metadataWindowBytes = 4 << 20
	metadataTailWindows = 16
)

func verifyClaudeCompletion(ctx context.Context, transcript, transcriptIdentity, nativeCwd string, request launch.NativeConversationInspection) error {
	if nativeCwd != "" {
		if err := matchWorkingDirectory(nativeCwd, request); err != nil {
			return err
		}
	}
	var latestCwd string
	err := foldMetadataTail(ctx, transcript, transcriptIdentity, func(state sessionlog.State, raw string) (sessionlog.State, error) {
		line, ok := remoteclaude.ParseTranscriptLine(raw)
		if !ok {
			return state, refuse(launch.NativeAdoptionSourceUnreadable, errors.New("invalid Claude transcript metadata"))
		}
		if line.SessionID != "" && line.SessionID != request.Conversation.ID {
			return state, refuse(launch.NativeAdoptionSourceUnreadable, errors.New("transcript carries another native session"))
		}
		if line.Cwd != "" {
			latestCwd = line.Cwd
		}
		next, _ := sessionlog.Fold(state, line, nil)
		return next, nil
	})
	if err != nil {
		return err
	}
	if latestCwd != "" {
		return matchWorkingDirectory(latestCwd, request)
	}
	if nativeCwd != "" {
		return nil
	}
	return matchWorkingDirectory("", request)
}

func matchWorkingDirectory(actual string, request launch.NativeConversationInspection) error {
	if actual == "" {
		return refuse(launch.NativeAdoptionCwdMismatch, errors.New("native working-directory metadata is missing"))
	}
	if _, _, err := sameDirectory(actual, request.Cwd, request.CwdIdentity); err != nil {
		return refuse(launch.NativeAdoptionCwdMismatch, fmt.Errorf("native cwd %s does not match declared cwd %s: %w", actual, request.Cwd, err))
	}
	return nil
}

// foldMetadataTail folds bounded tail windows through one fold function. It
// never expands a successful match with older history: the latest effective
// turn must be the one that proved completion.
func foldMetadataTail(ctx context.Context, path, expectedIdentity string, fold func(sessionlog.State, string) (sessionlog.State, error)) error {
	file, info, err := fsq.OpenRegularNoFollowBounded(path, 0)
	if err != nil {
		return refuse(launch.NativeAdoptionSourceUnreadable, err)
	}
	size := info.Size()
	fileIdentity, err := fsq.StableFileIdentityInfo(info)
	if err != nil {
		_ = file.Close()
		return refuse(launch.NativeAdoptionSourceUnreadable, err)
	}
	if expectedIdentity != "" && fileIdentity != expectedIdentity {
		_ = file.Close()
		return refuse(launch.NativeAdoptionSourceUnreadable, errors.New("source file changed before metadata inspection"))
	}
	if err := file.Close(); err != nil {
		return refuse(launch.NativeAdoptionSourceUnreadable, err)
	}
	end := size
	for window := 0; window < metadataTailWindows; window++ {
		if err := ctx.Err(); err != nil {
			return refuse(launch.NativeAdoptionSourceUnverified, err)
		}
		start := end - metadataWindowBytes
		if start < 0 {
			start = 0
		}
		var state sessionlog.State
		seenOpen := false
		offset := start
		for offset < size {
			chunk, err := remoteclaude.ReadTranscript(path, offset, offset == start && start > 0)
			if err != nil {
				return refuse(launch.NativeAdoptionSourceUnreadable, err)
			}
			if chunk.File != fileIdentity || chunk.Size != size {
				return refuse(launch.NativeAdoptionSourceUnreadable, errors.New("source file changed during inspection"))
			}
			for _, raw := range chunk.Lines {
				next, err := fold(state, raw)
				if err != nil {
					return err
				}
				state = next
				seenOpen = seenOpen || state.Open != nil
			}
			if chunk.Skipping {
				return refuse(launch.NativeAdoptionSourceUnreadable, errors.New("a source metadata line exceeds the read bound"))
			}
			if chunk.Next <= offset {
				if state.Open != nil {
					return refuse(launch.NativeAdoptionSourceIncomplete, errors.New("the source has an unfinished final turn"))
				}
				return refuse(launch.NativeAdoptionSourceUnreadable, errors.New("the source metadata is incomplete"))
			}
			offset = chunk.Next
		}
		if state.Open != nil {
			return refuse(launch.NativeAdoptionSourceIncomplete, errors.New("the source has an open final turn"))
		}
		if state.Last != nil && state.Last.End == sessionlog.EndDone && seenOpen {
			// A small-file read can finish before another writer appends a line.
			// Revalidate the source identity at that EOF before accepting the fold.
			chunk, err := remoteclaude.ReadTranscript(path, size, false)
			if err != nil || chunk.File != fileIdentity || chunk.Size != size {
				return refuse(launch.NativeAdoptionSourceUnreadable, errors.New("source file changed before completion proof committed"))
			}
			return nil
		}
		if state.Last != nil && state.Last.End != sessionlog.EndDone {
			return refuse(launch.NativeAdoptionSourceIncomplete, errors.New("the source's latest effective turn did not complete"))
		}
		if start == 0 {
			break
		}
		end = start
	}
	if size == 0 {
		return refuse(launch.NativeAdoptionSourceIncomplete, os.ErrNotExist)
	}
	return refuse(launch.NativeAdoptionSourceIncomplete, errors.New("no complete source turn is visible in the bounded tail"))
}
