//go:build darwin

package launch

import (
	"strings"
	"testing"
)

func TestReadGhosttyTTYColumnsRejectsNonTTYPath(t *testing.T) {
	if _, err := readGhosttyTTYColumns("/dev/null"); err == nil || !strings.Contains(err.Error(), "invalid ghostty tty path") {
		t.Fatalf("read /dev/null error = %v, want invalid tty path", err)
	}
}

func TestValidGhosttyTTYPath(t *testing.T) {
	for _, test := range []struct {
		path string
		want bool
	}{
		{path: "/dev/ttys001", want: true},
		{path: "/dev/ttys", want: false},
		{path: "/dev/ttys1/extra", want: false},
		{path: "/dev/ttys1x", want: false},
		{path: "/tmp/ttys001", want: false},
		{path: "/dev/ttys../001", want: false},
	} {
		if got := validGhosttyTTYPath(test.path); got != test.want {
			t.Errorf("validGhosttyTTYPath(%q) = %v, want %v", test.path, got, test.want)
		}
	}
}
