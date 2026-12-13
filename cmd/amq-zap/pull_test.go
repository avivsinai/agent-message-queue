//go:build !windows

package main

import "testing"

func TestParsePullArgs(t *testing.T) {
	env, peer, err := parsePullArgs([]string{"demo", "--from", "host.example"})
	if err != nil || env != "demo" || peer != "host.example" {
		t.Fatalf("parsePullArgs = %q %q %v", env, peer, err)
	}
	for _, args := range [][]string{
		{},
		{"demo"},
		{"demo", "--to", "host.example"},
		{"demo", "--from", ""},
		{"demo", "--from", "host.example", "extra"},
	} {
		if _, _, err := parsePullArgs(args); err == nil {
			t.Fatalf("parsePullArgs(%v) accepted invalid args", args)
		}
	}
}
