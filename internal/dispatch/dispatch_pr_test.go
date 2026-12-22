package dispatch

import (
	"fmt"
	"strings"
	"testing"
)

func TestReadDispatchPRReadsAndValidatesMergeTime(t *testing.T) {
	for _, test := range []struct {
		name     string
		mergedAt string
		wantErr  bool
	}{
		{name: "valid", mergedAt: "2026-12-10T12:00:00Z"},
		{name: "missing", wantErr: true},
		{name: "invalid", mergedAt: "not-a-time", wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			run := func(argv []string) ([]byte, error) {
				switch argv[0] {
				case "git":
					return []byte("https://github.com/example/project.git"), nil
				case "gh":
					if argv[1] == "pr" && argv[2] == "list" {
						return []byte(`[{"number":7,"body":"Bead: work-123"}]`), nil
					}
					if argv[1] == "pr" && argv[2] == "view" {
						timeField := ""
						if test.mergedAt != "" {
							timeField = fmt.Sprintf(`,"mergedAt":%q`, test.mergedAt)
						}
						return []byte(`{"number":7,"state":"MERGED","body":"Bead: work-123","mergeCommit":{"oid":"1111111111111111111111111111111111111111"}` + timeField + `}`), nil
					}
				}
				return nil, fmt.Errorf("unexpected command %v", argv)
			}
			readOrigin := func() (string, error) {
				return "https://github.com/example/project.git", nil
			}
			pr, err := ReadDispatchPR(run, readOrigin, "work-123", "", 7, true)
			if test.wantErr {
				if err == nil {
					t.Fatalf("merged PR = %+v", pr)
				}
				return
			}
			if err != nil || pr.MergedAt.IsZero() || pr.MergedAt.Second() != 0 {
				t.Fatalf("merged PR = %+v, %v", pr, err)
			}
		})
	}
}

func TestReadDispatchPRRefusalNamesAmbiguousPRsAndRemedy(t *testing.T) {
	for _, test := range []struct {
		name string
		rows string
		want []string
	}{
		{name: "two matching PRs", rows: `[{"number":100,"state":"MERGED","body":"Bead: work-123"},{"number":100,"state":"MERGED","body":"Bead: work-123"},{"number":20,"state":"OPEN","body":"Bead: work-123"}]`, want: []string{"#20 (open)", "#100 (merged)"}},
		{name: "two trailers", rows: `[{"number":2252,"body":"Bead: work-123\nBead: work-456"}]`, want: []string{"#2252 (unknown)"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			run := func(argv []string) ([]byte, error) {
				switch argv[0] {
				case "git":
					return []byte("https://github.com/example/project.git"), nil
				case "gh":
					if argv[1] == "pr" && argv[2] == "list" {
						if argv[len(argv)-1] != "number,state,body" {
							t.Fatalf("PR list fields = %q", argv[len(argv)-1])
						}
						return []byte(test.rows), nil
					}
				}
				return nil, fmt.Errorf("unexpected command %v", argv)
			}
			requested := 0
			if test.name == "two matching PRs" {
				requested = 20
			}
			readOrigin := func() (string, error) {
				return "https://github.com/example/project.git", nil
			}
			_, err := ReadDispatchPR(run, readOrigin, "work-123", "", requested, false)
			if err == nil {
				t.Fatal("ambiguous association was accepted")
			}
			remedy := "bd update work-123 --external-ref gh-2252"
			if requested > 0 {
				remedy = "bd update work-123 --external-ref gh-20"
			}
			for _, want := range append(test.want, remedy) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
			if test.name == "two matching PRs" && !strings.Contains(err.Error(), "#20 (open), #100 (merged)") {
				t.Errorf("PRs are not sorted and deduplicated: %q", err)
			}
		})
	}
}
