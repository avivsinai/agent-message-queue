package board

import (
	"encoding/binary"
	"time"

	"golang.org/x/sys/unix"
)

// ReadMachineLoad reads the whole computer. A failed system call leaves its
// values unknown.
func ReadMachineLoad(at time.Time) MachineLoad {
	l := MachineLoad{At: at.UTC()}
	// struct loadavg: three 32-bit fixed-point loads, padding, a 64-bit scale.
	if raw, err := unix.SysctlRaw("vm.loadavg"); err == nil && len(raw) == 24 {
		if scale := float64(binary.LittleEndian.Uint64(raw[16:])); scale > 0 {
			l.setLoad(float64(binary.LittleEndian.Uint32(raw))/scale, float64(binary.LittleEndian.Uint32(raw[4:]))/scale)
		}
	}
	if cores, ok := sysctlCount("hw.logicalcpu"); ok {
		l.Cores = int(cores)
	}
	// Free, file-backed and purgeable pages: Activity Monitor shows the last
	// two as cached files. The kernel's page size is not always the process's.
	var pages uint64
	for _, name := range []string{"vm.page_free_count", "vm.page_pageable_external_count", "vm.page_purgeable_count"} {
		count, ok := sysctlCount(name)
		if !ok {
			return l
		}
		pages += count
	}
	if size, ok := sysctlCount("vm.pagesize"); ok {
		l.AvailableMemoryBytes = pages * size
	}
	return l
}

// sysctlCount reads an unsigned value of either width the kernel uses.
func sysctlCount(name string) (uint64, bool) {
	raw, err := unix.SysctlRaw(name)
	switch {
	case err == nil && len(raw) == 4:
		return uint64(binary.LittleEndian.Uint32(raw)), true
	case err == nil && len(raw) == 8:
		return binary.LittleEndian.Uint64(raw), true
	}
	return 0, false
}
