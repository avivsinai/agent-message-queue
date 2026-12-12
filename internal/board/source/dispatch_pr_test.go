package source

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
			pr, err := ReadDispatchPR(run, "work-123", "", 7, true)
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
		body string
	}{
		{name: "two matching PRs", body: "Bead: work-123"},
		{name: "two trailers", body: "Bead: work-123\nBead: work-456"},
	} {
		t.Run(test.name, func(t *testing.T) {
			run := func(argv []string) ([]byte, error) {
				switch argv[0] {
				case "git":
					return []byte("https://github.com/example/project.git"), nil
				case "gh":
					if argv[1] == "pr" && argv[2] == "list" {
						return []byte(fmt.Sprintf(`[{"number":2251,"state":"MERGED","body":%q},{"number":2252,"state":"OPEN","body":%q}]`, test.body, test.body)), nil
					}
				}
				return nil, fmt.Errorf("unexpected command %v", argv)
			}
			_, err := ReadDispatchPR(run, "work-123", "", 2252, false)
			if err == nil {
				t.Fatal("ambiguous association was accepted")
			}
			for _, want := range []string{"#2251 (merged)", "#2252 (open)", "bd update work-123 --external-ref gh-2252"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
		})
	}
}
