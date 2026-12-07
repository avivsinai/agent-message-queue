//go:build !darwin && !linux

package main

import "os"

// ownedUID returns ^uint32(0) on platforms where os.FileInfo.Sys is not
// *syscall.Stat_t; the adoption check then fails closed ("file is not
// owned") and the caller performs a fresh start, per R1/R6.
func ownedUID(info os.FileInfo) uint32 { return ^uint32(0) }
