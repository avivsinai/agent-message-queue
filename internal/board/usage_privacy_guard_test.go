package board

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/presence"
)

const nativeMarkerSuffix = "--native-fixture-marker"

// Task-detail JSON is the one approved full-repository-path face. Other
// public faces may expose only its repository label.
const nativeModelTaskRepoPath = "ModelHistory.Tasks[0].Repo"

func nativeFaceRenderers(model Model) map[string]func() ([]byte, error) {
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
	// The Usage view is registered as cost. Render each selector window in
	// both CLI faces; HTML already includes the complete Cost face above.
	for _, window := range []string{"5h", "7d", "30d", "all"} {
		window := window
		faces["cost/"+window+"/json"] = func() ([]byte, error) {
			return json.Marshal(costViewFields(WithMachineHistoryWindow(model, window)))
		}
		faces["cost/"+window+"/text"] = func() ([]byte, error) {
			var out strings.Builder
			writeUsage(&out, WithMachineHistoryWindow(model, window))
			return []byte(out.String()), nil
		}
		faces["cost/"+window+"/html"] = func() ([]byte, error) {
			var out strings.Builder
			err := WriteHTML(&out, WithMachineHistoryWindow(model, window), "fixture")
			return []byte(out.String()), err
		}
	}
	return faces
}

func nativeOwnerAuditMarkerFaces(marked map[string]bool) map[string]func() ([]byte, error) {
	audit := markNativeStrings(reflect.ValueOf(OwnerAudit{}), "OwnerAudit", marked).Interface().(OwnerAudit)
	return map[string]func() ([]byte, error){
		"retro-owner-audits/json": func() ([]byte, error) { return json.Marshal([]OwnerAudit{audit}) },
	}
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

func nativeStatusFaces(t *testing.T, snapshot Snapshot, valid Model, marked map[string]bool) map[string]func() ([]byte, error) {
	t.Helper()
	if _, err := SelectView(t.Context(), "status", snapshot, &valid, false); err != nil {
		t.Fatalf("prepare Status privacy fixture: %v", err)
	}
	status := statusForModel(valid)
	if len(status.Teams) != 1 || len(status.Teams[0].Agents) != 1 || status.Teams[0].Agents[0].Activity == nil || len(status.Seats) == 0 || len(status.LeadTurns) == 0 {
		t.Fatalf("Status fixture is not populated: %+v", status)
	}
	// Status exposes a projection, not the marked Snapshot structure. Mark
	// that projection and exercise text separately with valid join fields.
	value := markNativeStrings(reflect.ValueOf(status), "Snapshot.Status", marked, true)
	activity := markNativeStrings(reflect.ValueOf(valid.Stations[0].HookActivity).Elem(), "Snapshot.Input.Results[0].Result.Roster[0].HookActivity", marked, true).Interface().(presence.HookActivity)
	valid.Stations[0].HookActivity = &activity
	var html strings.Builder
	if err := WriteHTML(&html, valid, "fixture"); err != nil {
		t.Fatalf("render Status privacy HTML: %v", err)
	}
	if !strings.Contains(html.String(), `id="view-status"`) || !strings.Contains(html.String(), `>fixture-seat<`) {
		t.Fatal("Status HTML privacy fixture is empty")
	}
	pane, err := PaneJSON(valid)
	if err != nil {
		t.Fatalf("render Status privacy pane: %v", err)
	}
	faces := map[string]func() ([]byte, error){
		"status/json": func() ([]byte, error) { return json.Marshal(value.Interface()) },
		"status/text": func() ([]byte, error) {
			var out strings.Builder
			writeStatus(&out, valid)
			return []byte(out.String()), nil
		},
		"status/html": func() ([]byte, error) { return []byte(html.String()), nil },
	}
	const token, host = "fixture-route-token", "board.fixture:4444"
	handler := (&Live{model: valid, page: []byte(html.String()), paneJSON: pane, windowViews: map[string]liveView{}}).Handler(token, host)
	for _, path := range []string{"/", "/model.json", "/pane.json"} {
		path := path
		faces["serve"+path] = func() ([]byte, error) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://"+host+"/"+token+path, nil))
			if response.Code != http.StatusOK {
				return nil, fmt.Errorf("served %s: HTTP %d: %s", path, response.Code, response.Body.String())
			}
			return response.Body.Bytes(), nil
		}
	}
	return faces
}

func TestNativeFieldMarkersMatchReviewedVisibility(t *testing.T) {
	snapshot := fixtureNativeTeamSnapshot(t)
	marked := map[string]bool{}
	changed := markNativeStrings(reflect.ValueOf(&snapshot).Elem(), "Snapshot", marked)
	if !changed.CanInterface() {
		t.Fatal("root marker value is not addressable")
	}
	model := changed.Interface().(Snapshot).Project(DefaultConfig(), snapshot.PublishedAt, "fixture")
	// Start from a fully populated retained-history fixture. Plant a native
	// session ID, then mark every source string before the public projection.
	historyModel, historyView := machineHistoryFixtureModel(t)
	historyView.Merge.Buckets[0].Session = fixtureNativeSessionID
	historyView.Merge.Buckets[0].Cwd = "/fixture/private/history"
	history := markNativeStrings(reflect.ValueOf(&historyView).Elem(),
		"Snapshot.MachineHistoryData", marked).Interface().(usage.HistoryViewSnapshot)
	// A native directory basename must stay an opaque container reference.
	// The field-shaped suffix lets the reflection golden identify its source.
	for i := range history.Merge.Buckets {
		field := fmt.Sprintf("Snapshot.MachineHistoryData.Merge.Buckets[%d].Cwd", i)
		history.Merge.Buckets[i].Cwd = "/fixture/019f0000-0000-7000-8000-000000000001-" + field + nativeMarkerSuffix
	}
	model.Roster = historyModel.Roster
	model = WithMachineHistorySnapshot(model, &history)
	// Mark the complete public projection too. Window renders below still
	// project it from the marked raw document, so both paths are exercised.
	model.MachineHistory = markNativeStrings(reflect.ValueOf(model.MachineHistory),
		"Snapshot.MachineHistory", marked).Interface().(*MachineHistory)
	// Global string markers invalidate source facts used during projection.
	// Build Team from a valid model first, then marker it without turning empty
	// redacted fields back into values. A raw session ID would become a marker.
	teamModel := snapshot.Project(DefaultConfig(), snapshot.PublishedAt, "fixture")
	prepareNativeTeam(t, snapshot, &teamModel)
	model.TeamPage = markNativeStrings(reflect.ValueOf(&teamModel.TeamPage).Elem(), "Snapshot.TeamPage", marked, true).Interface().(TeamViewPage)
	seen := map[string][]string{}
	faces := nativeFaceRenderers(model)
	for name, render := range nativeStatusFaces(t, snapshot, teamModel, marked) {
		faces[name] = render
	}
	// Collect typed evidence before markers invalidate its metadata, then mark
	// the public history like the Team page above.
	markNativeModelHistoryFace(t, snapshot, faces, marked)
	for name, render := range nativeOwnerAuditMarkerFaces(marked) {
		faces[name] = render
	}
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
