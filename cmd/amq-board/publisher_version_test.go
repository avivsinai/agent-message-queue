package main

import (
	"strings"
	"testing"
)

func TestOlderPublisherNotice(t *testing.T) {
	tests := []struct {
		name, publisher, reader string
		older                   bool
	}{
		{name: "older publisher", publisher: "0.200.0", reader: "0.201.0", older: true},
		{name: "same version", publisher: "0.201.0", reader: "0.201.0"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := OlderPublisherNotice(test.publisher, test.reader)
			if test.older {
				want := "published by amq-board 0.200.0; this is 0.201.0. Restart the watch (amq-board sync --watch), or run amq-board service install again, to publish with 0.201.0."
				if got != want {
					t.Fatalf("notice = %q, want %q", got, want)
				}
				if strings.Count(got, "0.200.0") != 1 || strings.Count(got, "0.201.0") != 2 {
					t.Fatalf("notice has wrong versions: %q", got)
				}
				return
			}
			if got != "" {
				t.Fatalf("same-version notice = %q, want none", got)
			}
		})
	}
}
