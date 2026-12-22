package board

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"testing"
)

// Regression for PR #2827 r4 findings 4 and 5: board query path scrubbing must
// strip only whole absolute directory paths, skip the filesystem root and
// relative "." inputs, and remove directory prefixes from plain errors.
func TestScrubBoardQueryPathHandling(t *testing.T) {
	baseRoot := filepath.Join(t.TempDir(), "srv-q")
	home := filepath.Join(t.TempDir(), "home-u")
	fsRoot := filepath.VolumeName(baseRoot) + string(filepath.Separator)

	for _, tc := range []struct {
		name     string
		text     string
		baseRoot string
		home     string
		want     string
	}{
		{
			name:     "filesystem root home preserves slashes",
			text:     "read meta/board.json: invalid",
			baseRoot: baseRoot,
			home:     fsRoot,
			want:     "read meta/board.json: invalid",
		},
		{
			name:     "sibling prefix is not partially replaced",
			text:     "open " + baseRoot + "-old/ext/f: denied",
			baseRoot: baseRoot,
			home:     home,
			want:     "open " + baseRoot + "-old/ext/f: denied",
		},
		{
			name:     "relative dot root preserves filenames",
			text:     "board.json: key stale_after invalid",
			baseRoot: ".",
			home:     home,
			want:     "board.json: key stale_after invalid",
		},
		{
			name:     "child path strips directory prefix",
			text:     "corrupt " + filepath.Join(baseRoot, "ext", "f") + ": bad json",
			baseRoot: baseRoot,
			home:     home,
			want:     "corrupt " + filepath.Join("ext", "f") + ": bad json",
		},
		{
			name:     "bare directory at component boundary becomes root marker",
			text:     "stat " + baseRoot + ": permission denied",
			baseRoot: baseRoot,
			home:     home,
			want:     "stat <root>: permission denied",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := scrubBoardQueryText(tc.text, tc.baseRoot, tc.home)
			if got != tc.want {
				t.Fatalf("scrubBoardQueryText(%q) = %q, want %q", tc.text, got, tc.want)
			}
		})
	}

	t.Run("scrubBoardQueryError removes directory paths from errors", func(t *testing.T) {
		plainErr := fmt.Errorf("snapshot %s is corrupt", filepath.Join(baseRoot, "extensions", "board", "state.json"))
		gotPlain := scrubBoardQueryError(plainErr, baseRoot, home)
		wantPlain := "snapshot " + filepath.Join("extensions", "board", "state.json") + " is corrupt"
		if gotPlain != wantPlain {
			t.Fatalf("scrubBoardQueryError(plain) = %q, want %q", gotPlain, wantPlain)
		}

		pathErr := &fs.PathError{Op: "open", Path: filepath.Join(home, "board.json"), Err: fs.ErrPermission}
		gotPath := scrubBoardQueryError(pathErr, baseRoot, home)
		if gotPath != fs.ErrPermission.Error() {
			t.Fatalf("scrubBoardQueryError(PathError) = %q, want %q", gotPath, fs.ErrPermission.Error())
		}
	})
}
