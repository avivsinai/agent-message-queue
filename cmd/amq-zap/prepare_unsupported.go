//go:build !darwin && !linux

package main

import (
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

func writeStagedFile(string, string, []byte) error { return errPreparePlatform }
func preparePlanParents(string, *zaptx.Plan) error { return errPreparePlatform }
