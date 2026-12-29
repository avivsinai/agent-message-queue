package route

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDispatchWIPLimit(t *testing.T) {
	for _, tc := range []struct {
		dispatch string
		want     int
		refused  bool
	}{
		{dispatch: `{"lead":"lead","wip_limit":2}`, want: 2},
		{dispatch: `{"lead":"lead"}`},
		{dispatch: `{"wip_limit":0}`, refused: true},
		{dispatch: `{"wip_limit":-1}`, refused: true},
		{dispatch: `{"wip_limit":1.5}`, refused: true},
		{dispatch: `{"wip_limit":"2"}`, refused: true},
	} {
		file := AmqrcFile{Dir: t.TempDir()}
		// A wrong value must not stop other commands from reading the file.
		if err := json.Unmarshal([]byte(`{"root":".agent-mail","dispatch":`+tc.dispatch+`}`), &file.Config); err != nil {
			t.Fatalf("%s: %v", tc.dispatch, err)
		}
		got, err := file.DispatchWIPLimit()
		if got != tc.want || (err != nil) != tc.refused || tc.refused && !strings.Contains(err.Error(), "dispatch.wip_limit") {
			t.Errorf("%s: limit %d, error %v", tc.dispatch, got, err)
		}
	}
}
