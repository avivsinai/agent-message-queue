package manifest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadAbsentFileYieldsZeroAdapters(t *testing.T) {
	f, err := Load(filepath.Join(t.TempDir(), "manifest.json"))
	if err != nil {
		t.Fatalf("Load absent: %v", err)
	}
	if len(f.Adapters) != 0 {
		t.Fatalf("got %d adapters, want 0", len(f.Adapters))
	}
	if f.SchemaVersion != SchemaVersion {
		t.Fatalf("schema_version=%d, want %d", f.SchemaVersion, SchemaVersion)
	}
}

func TestValidateRejectsDuplicateTarget(t *testing.T) {
	f := File{
		SchemaVersion: SchemaVersion,
		Layer:         Layer,
		Adapters: []Adapter{
			{Kind: "fake", Target: "dup", Epoch: "e_1"},
			{Kind: "fake", Target: "dup", Epoch: "e_2"},
		},
	}
	err := Validate(f)
	if err == nil {
		t.Fatal("Validate accepted duplicate target")
	}
	dup, ok := err.(*ErrDuplicateTarget)
	if !ok {
		t.Fatalf("got %T, want *ErrDuplicateTarget", err)
	}
	if dup.Target != "dup" {
		t.Fatalf("dup target=%q, want %q", dup.Target, "dup")
	}
}

func TestValidateRejectsEpochOnNonFake(t *testing.T) {
	f := File{
		SchemaVersion: SchemaVersion,
		Layer:         Layer,
		Adapters: []Adapter{
			{Kind: "codex", Target: "cx-1", Epoch: "cx-123"},
		},
	}
	err := Validate(f)
	if err == nil {
		t.Fatal("Validate accepted epoch on non-fake")
	}
	e, ok := err.(*ErrEpochOnNonFake)
	if !ok {
		t.Fatalf("got %T, want *ErrEpochOnNonFake", err)
	}
	if e.Kind != "codex" {
		t.Fatalf("kind=%q, want codex", e.Kind)
	}
}

func TestLoadValidManifest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "manifest.json")
	cfg, _ := json.Marshal(map[string]string{"socket": "/tmp/x", "thread": "t1"})
	doc := File{
		SchemaVersion: SchemaVersion,
		Layer:         Layer,
		Adapters: []Adapter{
			{Kind: "fake", Target: "fake", Epoch: "e_1"},
			{Kind: "codex", Target: "cx-1", Config: cfg},
		},
	}
	data, _ := json.Marshal(doc)
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}
	f, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(f.Adapters) != 2 {
		t.Fatalf("got %d adapters, want 2", len(f.Adapters))
	}
}

// Regression (compat pass, ruling rr): an older binary dropped the `links`
// block when it rewrote a manifest it did not fully know. A rewrite now keeps
// every top-level key this binary does not know, while a key it knows (links)
// can still be removed.
func TestWriteKeepsUnknownTopLevelKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "manifest.json")
	if err := os.WriteFile(path, []byte(`{"schema_version":2,"layer":"remote","adapters":[],"links":[{"name":"x","url":"wss://l.example.test/","shares":[]}],"future":{"k":1}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	f.Links = nil // a link removed
	if err := Write(path, f); err != nil {
		t.Fatal(err)
	}
	var out map[string]json.RawMessage
	data, _ := os.ReadFile(path)
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	var future struct{ K int }
	if json.Unmarshal(out["future"], &future) != nil || future.K != 1 {
		t.Fatalf("unknown key lost: %s", data)
	}
	if _, kept := out["links"]; kept {
		t.Fatalf("a removed known key came back: %s", data)
	}
}

// The manifest holds the owner key and channel ids, so it is private to the
// owner like every other AMQ state file (audit 2026-11-10).
func TestWriteIsOwnerOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "remote", "manifest.json")
	if err := Write(path, File{}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("manifest mode = %v, want 0600", fi.Mode().Perm())
	}
}

// The approvals policy is a share field with two values: terminal (the
// default, also written as empty) and link. Anything else refuses the share.
func TestValidLinkShareApprovalsPolicy(t *testing.T) {
	ok := LinkShare{Binding: "session", Consent: "passkey", Tools: "read"}
	if err := ValidLinkShare(ok); err != nil {
		t.Fatalf("empty approvals: %v", err)
	}
	if err := ValidLinkShare(LinkShare{Binding: "session", Consent: "passkey", Tools: "read", Approvals: "terminal"}); err != nil {
		t.Fatalf("terminal: %v", err)
	}
	if err := ValidLinkShare(LinkShare{Binding: "session", Consent: "passkey", Tools: "read", Approvals: "link"}); err != nil {
		t.Fatalf("link: %v", err)
	}
	if err := ValidLinkShare(LinkShare{Binding: "session", Consent: "passkey", Tools: "read", Approvals: "auto"}); err == nil {
		t.Fatal("an unknown approvals policy was accepted")
	}
}

// TestLinkEventsNeedsSchemaVersion3 pins that an events block on a link is
// refused unless manifest schema_version is 3 (the version that admits it).
func TestLinkEventsNeedsSchemaVersion3(t *testing.T) {
	base := File{
		Layer: Layer,
		Links: []Link{{
			Name: "ada", URL: "wss://example.test/link",
			Shares: []LinkShare{{Binding: "pi", Consent: "local"}},
			Events: &LinkEvents{
				Enabled: true,
				Subscriptions: []EventSubscription{
					{To: []string{"claude"}, Sources: []string{"slack"}},
				},
			},
		}},
	}

	// schema_version 2 rejects the events block.
	f2 := base
	f2.SchemaVersion = RelaySchemaVersion
	if err := Validate(f2); err == nil {
		t.Fatalf("schema_version 2 must reject a link with events")
	}

	// schema_version 3 accepts it.
	f3 := base
	f3.SchemaVersion = LinkEventsConfigVersion
	if err := Validate(f3); err != nil {
		t.Fatalf("schema_version 3 must accept a valid events block: %v", err)
	}

	// Enabled with no subscriptions refuses.
	f4 := base
	f4.SchemaVersion = LinkEventsConfigVersion
	f4.Links[0].Events = &LinkEvents{Enabled: true}
	if err := Validate(f4); err == nil {
		t.Fatalf("enabled with no subscriptions must refuse")
	}

	// Invalid recipient handle refuses.
	f5 := base
	f5.SchemaVersion = LinkEventsConfigVersion
	f5.Links[0].Events = &LinkEvents{
		Enabled:       true,
		Subscriptions: []EventSubscription{{To: []string{"Not A Handle!!"}}},
	}
	if err := Validate(f5); err == nil {
		t.Fatalf("invalid recipient handle must refuse")
	}

	// Notify must be wake or passive.
	f6 := base
	f6.SchemaVersion = LinkEventsConfigVersion
	f6.Links[0].Events = &LinkEvents{
		Enabled:       true,
		Subscriptions: []EventSubscription{{To: []string{"claude"}, Notify: "urgent"}},
	}
	if err := Validate(f6); err == nil {
		t.Fatalf("notify=urgent must refuse")
	}
}

// TestValidLinkEventsDefaults covers the effective default values.
func TestValidLinkEventsDefaults(t *testing.T) {
	e := &LinkEvents{}
	if got := e.BatchWindowSecondsEffective(); got != 60 {
		t.Errorf("default batch_window_s = %d, want 60", got)
	}
	if got := e.MaxEventsPerMailEffective(); got != 20 {
		t.Errorf("default max_events_per_mail = %d, want 20", got)
	}
	e.BatchWindowSeconds = 5
	e.MaxEventsPerMail = 7
	if got := e.BatchWindowSecondsEffective(); got != 5 {
		t.Errorf("explicit batch_window_s = %d, want 5", got)
	}
	if got := e.MaxEventsPerMailEffective(); got != 7 {
		t.Errorf("explicit max_events_per_mail = %d, want 7", got)
	}
}
