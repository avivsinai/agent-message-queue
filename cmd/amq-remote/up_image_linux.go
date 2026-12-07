//go:build linux

package main

// The kernel keeps this link bound to the incumbent up image even after the
// installed file or its package-manager symlink is replaced.
func upIncumbentImage() string { return "/proc/self/exe" }
