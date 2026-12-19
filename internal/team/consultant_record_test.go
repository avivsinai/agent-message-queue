package team

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestLaunchedRecordReadsConsultantWithoutChangingCoderIdentity(t *testing.T) {
	record := testRecord(t.TempDir(), "alpha")
	record.Coders = []Seat{
		{Handle: "alpha-consultant-1", Role: "consultant", Program: "pi", Model: "consultant-model", Worktree: record.Repo},
		{Handle: "alpha-1", Program: "codex", Model: "coder-model", Worktree: filepath.Join(record.Repo, ".worktrees", "alpha-coder-1")},
	}
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeRecord(raw)
	if err != nil || len(decoded.Coders) != 2 || decoded.Coders[0].Role != "consultant" || decoded.Coders[1].Role != "" {
		t.Fatalf("mixed record = %+v, %v", decoded, err)
	}
	for _, test := range []struct {
		name   string
		mutate func(*Record)
	}{
		{name: "unknown role", mutate: func(r *Record) { r.Coders[0].Role = "reviewer" }},
		{name: "wrong consultant handle", mutate: func(r *Record) { r.Coders[0].Handle = "alpha-2" }},
		{name: "consultant worktree", mutate: func(r *Record) { r.Coders[0].Worktree = filepath.Join(r.Repo, ".worktrees", "alpha-consultant-1") }},
		{name: "coder handle follows array", mutate: func(r *Record) { r.Coders[1].Handle = "alpha-2" }},
		{name: "lead role", mutate: func(r *Record) { r.Lead.Role = "consultant" }},
		{name: "duplicate launched handle", mutate: func(r *Record) { r.Coders[1] = r.Coders[0] }},
	} {
		t.Run(test.name, func(t *testing.T) {
			changed := record
			changed.Coders = append([]Seat(nil), record.Coders...)
			test.mutate(&changed)
			raw, err := json.Marshal(changed)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := decodeRecord(raw); err == nil {
				t.Fatalf("invalid mixed record was accepted: %+v", changed)
			}
		})
	}
}

func TestLaunchedRecordConsultantNumberLimit(t *testing.T) {
	record := testRecord(t.TempDir(), "alpha")
	record.Coders = []Seat{{Role: "consultant", Program: "pi", Model: "consultant-model", Worktree: record.Repo}}
	for _, test := range []struct {
		number string
		valid  bool
	}{{"9999", true}, {"10000", false}} {
		t.Run(test.number, func(t *testing.T) {
			record.Coders[0].Handle = "alpha-consultant-" + test.number
			raw, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			_, err = decodeRecord(raw)
			if test.valid && err != nil {
				t.Fatalf("consultant number %s was refused: %v", test.number, err)
			}
			if !test.valid && err == nil {
				t.Fatalf("consultant number %s was accepted", test.number)
			}
		})
	}
}
