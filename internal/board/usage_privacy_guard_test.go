package board

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

const nativeMarkerSuffix = "--native-fixture-marker"

// Task-detail JSON is the one approved full-repository-path face. Other
// public faces may expose only its repository label.
const nativeModelTaskRepoPath = "ModelHistory.Tasks[0].Repo"

func nativeFaceRenderers(model Model, snapshots ...Snapshot) map[string]func() ([]byte, error) {
	faces := map[string]func() ([]byte, error){
		"model/json": func() ([]byte, error) { return json.Marshal(model) },
		"page-model": func() ([]byte, error) { return json.Marshal(buildPageModel(model)) },
		"html": func() ([]byte, error) {
			var out strings.Builder
			err := WriteHTML(&out, model, "fixture")
			return []byte(out.String()), err
		},
		"pane": func() ([]byte, error) { return PaneJSON(model) },
		"check": func() ([]byte, error) {
			problems, err := Check(model, DefaultConfig(), model.GeneratedAt)
			if err != nil {
				return nil, err
			}
			return json.Marshal(problems)
		},
	}
	if len(snapshots) > 0 {
		snapshot := snapshots[0]
		faces["catalogue/json"] = func() ([]byte, error) { return json.Marshal(snapshot.Catalogue()) }
	}
	for _, view := range boardViews {
		view := view
		faces[view.ID+"/json"] = func() ([]byte, error) { return json.Marshal(view.JSONFields(model)) }
		faces[view.ID+"/text"] = func() ([]byte, error) {
			var out strings.Builder
			err := view.WriteText(&out, model)
			return []byte(out.String()), err
		}
		if view.ID == "models" {
			faces["models/html"] = func() ([]byte, error) {
				var out strings.Builder
				err := writePage(&out, model, buildPage(model, "fixture"), viewRegistry{view}, pageTemplate)
				return []byte(out.String()), err
			}
		}
	}
	return faces
}

// markNativeStrings clones every reachable value while planting a unique
// marker in strings, string slices and string map keys. A future exported
// string field is marked without editing the fixture. Binary and time values
// remain bytes rather than being treated as identifiers. With keepEmpty,
// redacted empty strings stay empty so their visibility is tested correctly.
func markNativeStrings(value reflect.Value, path string, marked map[string]bool, keepEmpty ...bool) reflect.Value {
	switch value.Kind() {
	case reflect.Pointer:
		if value.IsNil() {
			return value
		}
		out := reflect.New(value.Type().Elem())
		out.Elem().Set(markNativeStrings(value.Elem(), path, marked, keepEmpty...))
		return out
	case reflect.Interface:
		if value.IsNil() {
			return value
		}
		out := reflect.New(value.Type()).Elem()
		out.Set(markNativeStrings(value.Elem(), path, marked, keepEmpty...))
		return out
	case reflect.Struct:
		if value.Type() == reflect.TypeOf(time.Time{}) {
			return value
		}
		out := reflect.New(value.Type()).Elem()
		out.Set(value)
		for i := range value.NumField() {
			field := out.Field(i)
			if !field.CanSet() {
				continue
			}
			field.Set(markNativeStrings(field, path+"."+value.Type().Field(i).Name, marked, keepEmpty...))
		}
		return out
	case reflect.String:
		marked[path] = true
		if len(keepEmpty) == 1 && keepEmpty[0] && value.String() == "" {
			return value
		}
		out := reflect.New(value.Type()).Elem()
		out.SetString(path + nativeMarkerSuffix)
		return out
	case reflect.Slice:
		if value.IsNil() || value.Type().Elem().Kind() == reflect.Uint8 {
			return value
		}
		out := reflect.MakeSlice(value.Type(), value.Len(), value.Len())
		for i := range value.Len() {
			out.Index(i).Set(markNativeStrings(value.Index(i), fmt.Sprintf("%s[%d]", path, i), marked, keepEmpty...))
		}
		return out
	case reflect.Array:
		out := reflect.New(value.Type()).Elem()
		for i := range value.Len() {
			out.Index(i).Set(markNativeStrings(value.Index(i), fmt.Sprintf("%s[%d]", path, i), marked, keepEmpty...))
		}
		return out
	case reflect.Map:
		if value.IsNil() {
			return value
		}
		out := reflect.MakeMapWithSize(value.Type(), value.Len())
		iter := value.MapRange()
		for iter.Next() {
			key := iter.Key()
			keyPath, valuePath := path, path
			if key.Kind() == reflect.String {
				keyPath = path + ".mapKey[" + strconv.Quote(key.String()) + "]"
				valuePath = path + ".value[" + strconv.Quote(key.String()) + "]"
			} else if key.CanInterface() {
				keyPath = fmt.Sprintf("%s.mapKey[%v]", path, key.Interface())
				valuePath = fmt.Sprintf("%s.value[%v]", path, key.Interface())
			}
			out.SetMapIndex(
				markNativeStrings(key, keyPath, marked, keepEmpty...),
				markNativeStrings(iter.Value(), valuePath, marked, keepEmpty...),
			)
		}
		return out
	default:
		return value
	}
}

// The golden file is the reviewed public/private classification of every
// planted marker. The valid evidence-flow regression remains separate: this
// forward-looking guard also rejects an unclassified field that is dropped.
// All-string markers can invalidate source joins and states, so valid native
// source shapes get their own planted-ID projection test as well.
func nativeFaceContains(data []byte, marker string) bool {
	if bytes.Contains(data, []byte(marker)) || bytes.Contains(data, []byte(html.EscapeString(marker))) {
		return true
	}
	encoded, err := json.Marshal(marker)
	return err == nil && len(encoded) >= 2 && bytes.Contains(data, encoded[1:len(encoded)-1])
}

type nativeMarkerGolden struct {
	Version int             `json:"version"`
	Paths   map[string]bool `json:"paths"`
}

// addNativeMarkerTaskContainers is the synthetic field-enumeration fixture.
// All-string marking invalidates its joins. Valid source-shaped records and
// planted native IDs are checked separately by the container projection test.
func addNativeMarkerTaskContainers(t *testing.T, snapshot *Snapshot) {
	t.Helper()
	items := []Item{
		{Namespace: "/fixture/codex", Source: "codex-goals", Ref: Ref{Kind: "codex-goal", ID: "119f0000-0000-4000-8000-000000000001"}, Container: "019f0000-0000-7000-8000-000000000001", Title: "fixture Codex goal", State: StateActive, Structural: true},
		{Namespace: "/fixture/claude", Source: "claude-tasks", Ref: Ref{Kind: "claude-task", ID: "1"}, Container: "fixture-private-list-7598", Title: "fixture Claude task", State: StateActive, Structural: true},
	}
	for i, item := range items {
		alias := item.Source + ":" + item.Namespace + ":" + item.Ref.ID
		id := fmt.Sprintf("task-%032x", i+1)
		// These synthetic records exercise marker enumeration through public
		// redirects. Real native aliases remain in private facts under a stable
		// task ID, and valid source-shaped projections are tested separately.
		snapshot.Tasks[id] = Task{ID: id, Title: item.Title, Fact: item, Authority: alias, Aliases: []string{alias}, RedirectTo: "task-canonical"}
		snapshot.Facts[alias] = AliasFact{Alias: alias, Fact: item, ObservedAt: snapshot.PublishedAt}
	}
}

func TestNativeFieldMarkersMatchReviewedVisibility(t *testing.T) {
	snapshot := fixtureNativeTeamSnapshot(t)
	addNativeMarkerTaskContainers(t, &snapshot)
	marked := map[string]bool{}
	changed := markNativeStrings(reflect.ValueOf(&snapshot).Elem(), "Snapshot", marked)
	if !changed.CanInterface() {
		t.Fatal("root marker value is not addressable")
	}
	markedSnapshot := changed.Interface().(Snapshot)
	model := markedSnapshot.Project(DefaultConfig(), snapshot.PublishedAt, "fixture")
	// Global string markers invalidate source facts used during projection.
	// Build Team from a valid model first, then marker it without turning empty
	// redacted fields back into values. A raw session ID would become a marker.
	teamModel := snapshot.Project(DefaultConfig(), snapshot.PublishedAt, "fixture")
	prepareNativeTeam(t, snapshot, &teamModel)
	model.TeamPage = markNativeStrings(reflect.ValueOf(&teamModel.TeamPage).Elem(), "Snapshot.TeamPage", marked, true).Interface().(TeamViewPage)
	seen := map[string][]string{}
	faces := nativeFaceRenderers(model, markedSnapshot)
	// Collect typed evidence before markers invalidate its metadata, then mark
	// the public history like the Team page above.
	markNativeModelHistoryFace(t, snapshot, faces, marked)
	for name, render := range faces {
		data, err := render()
		if err != nil {
			t.Fatalf("render %s: %v", name, err)
		}
		for path := range marked {
			if nativeFaceContains(data, path+nativeMarkerSuffix) {
				seen[path] = append(seen[path], name)
			}
		}
	}
	golden := nativeMarkerGolden{}
	data, err := os.ReadFile("testdata/usage_privacy_markers.json")
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err == nil {
		if err := json.Unmarshal(data, &golden); err != nil {
			t.Fatal(err)
		}
		if golden.Version != 1 {
			t.Fatalf("unsupported reviewed marker schema %d", golden.Version)
		}
	}
	actual := nativeMarkerGolden{Version: 1, Paths: map[string]bool{}}
	for path := range marked {
		_, public := seen[path]
		actual.Paths[path] = public
		want, classified := golden.Paths[path]
		if !classified {
			t.Errorf("unclassified native marker: %s", path)
		} else if path == nativeModelTaskRepoPath {
			if !public || !want || len(seen[path]) != 1 || seen[path][0] != "model-history/json" {
				t.Errorf("task repository path visible outside task-detail JSON: %v", seen[path])
			}
		} else if public != want {
			t.Errorf("marker visibility changed for %s: public=%v, want %v; faces %v", path, public, want, seen[path])
		}
	}
	for path := range golden.Paths {
		if _, planted := marked[path]; !planted {
			t.Errorf("stale reviewed marker path: %s", path)
		}
	}
	if t.Failed() {
		out, err := json.MarshalIndent(actual, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("current classification for review (not automatically accepted):\n%s", out)
	}
}
