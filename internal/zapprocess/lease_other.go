//go:build !linux && !darwin

package zapprocess

import "github.com/avivsinai/agent-message-queue/internal/selfupgrade"

func holdsWriterLease(int, string) bool { return false }

func matchesRemote(int, selfupgrade.ImageEvidence) bool { return false }
