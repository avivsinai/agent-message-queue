package source

import (
	"fmt"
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
