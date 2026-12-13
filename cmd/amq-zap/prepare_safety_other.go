//go:build !darwin && !linux

package main

import (
	"errors"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

var errPreparePlatform = errors.New("UNSUPPORTED_LAYOUT: destination staging durability and device checks require darwin or linux")

func requireFreeSpace(string, int64) error                   { return errPreparePlatform }
func availableBytes(string) (int64, error)                   { return 0, errPreparePlatform }
func requireSameDevice(string, string, string, string) error { return errPreparePlatform }
func syncStagedTree(*fsq.DeliveryRoot, string) error         { return errPreparePlatform }
