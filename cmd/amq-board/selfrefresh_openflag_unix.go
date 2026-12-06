//go:build darwin || linux

package main

import "syscall"

// openRecordFlags for serve.<pid>.json. O_NOFOLLOW makes a symlink race
// between the adoption check and the open a syscall failure; the subsequent
// fstat then identifies the inode the kernel actually handed me. CLOEXEC is
// chosen for symmetry — the descriptor is read synchronously then closed
// before any child is started on this image.
const openRecordFlags = syscall.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
