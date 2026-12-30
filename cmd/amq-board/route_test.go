package main

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/route"
)

func routeCommandReport() board.RouteReport {
	minutes := func(value float64) *float64 { return &value }
	in := route.Input{
		Task: route.Task{ID: "demo-a", Class: "bug"}, Others: []route.Task{{ID: "demo-b", Class: "feature"}},
		Candidates: []route.Candidate{{Model: "model-a", Account: "one"}, {Model: "model-b", Account: "two"}, {Model: "model-c"}},
		Quanta:     map[string]int{"one": 1, "two": 20},
		Outcomes: []route.Outcome{
			{Class: "bug", Model: "model-a", Matured: true, Clean: true, Minutes: minutes(25)},
			{Class: "bug", Model: "model-b", Matured: true, Clean: true, Minutes: minutes(30), CostUSD: minutes(0.5)},
			{Class: "bug", Model: "model-b"},
			{Class: "feature", Model: "model-a", Matured: true, Clean: true, Minutes: minutes(20)},
			{Class: "feature", Model: "model-b", Matured: true, Clean: true, Minutes: minutes(40)},
		},
	}
	result := route.Rank(in)
	left, k := 1.5, 1
	since := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	return board.RouteReport{
		Schema: board.RouteSchema, PublishedAt: since, TaskID: "demo-a", Class: "bug", OtherReady: 1, ReservePercent: 1,
		Window:      board.ModelsWindow{Since: since, Until: since.Add(24 * time.Hour), Covered: true},
		Recommended: &result.Rows[0].Candidate, Candidates: result.Rows,
		Accounts: []board.RouteAccount{{Account: "one", LeftPercent: &left, Quanta: &k, Gains: result.Gains["one"]}},
	}
}

func TestRouteTextShowsEveryTermOfTheScore(t *testing.T) {
	var out bytes.Buffer
	if err := writeRoute(&out, routeCommandReport(), false); err != nil {
		t.Fatal(err)
	}
	// demo-b is worth 60*1/20 = 3 on account one and 60*1/30 = 2 with model-c.
	want := `Route demo-a: class bug, 1 other ready tasks
Window: 2026-06-01T00:00:00Z to 2026-06-02T00:00:00Z, coverage complete, left out: 0 without a model, 0 without a class
Recommended: model-b on two

model    account  s  n  pending  mu      p_hat   minutes   deliveries_per_hr  k   opportunity_cost  net_score  cost_usd  cost_status           reason
model-b  two      1  1  1        1.0000  1.0000  30.0000   2.0000             20  0.0000            2.0000     0.5000    ok                    k=20, 0 competing: spare capacity
model-a  one      1  1  0        1.0000  1.0000  25.0000   2.4000             1   1.0000            1.4000     -         unavailable (0 of 1)  k=1, 1 competing: displaces demo-b
model-c  unknown  0  0  0        1.0000  1.0000  27.5000*  2.1818             -   -                 -          -         unavailable (0 of 0)  account quota unknown; ranked by deliveries_per_hr after priced rows

one: 1.50% left, k=1, gains of other ready tasks: demo-b 1.0000

p_hat = (s + 4*mu) / (n + 4); mu = clean rate of the other models in the class, else 0.5
deliveries_per_hr = 60 * (p_hat - 0*cost_usd) / (minutes + 0); * = mean of the class
k = floor(percent left / 1); opportunity_cost = k-th largest gain, 0 when fewer than k
net_score = deliveries_per_hr - opportunity_cost
`
	if out.String() != want {
		t.Fatalf("text:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestRouteJSONKeepsUnknownNumbersNull(t *testing.T) {
	var out bytes.Buffer
	if err := writeRoute(&out, routeCommandReport(), true); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Schema     string
		Candidates []map[string]any
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	row := got.Candidates[2]
	for _, field := range []string{"opportunity_cost", "net_score", "cost_usd"} {
		if value, present := row[field]; !present || value != nil {
			t.Errorf("%s = %v, present %t", field, value, present)
		}
	}
	if got.Schema != board.RouteSchema || row["cost_unavailable"] != true || row["cost_status"] != "unavailable" || row["model"] != "model-c" {
		t.Fatalf("json = %s", out.String())
	}
}

func TestParseRouteAcceptsFlagsAroundTheBead(t *testing.T) {
	command, err := parseRoute([]string{"--gamma", "0.2", "demo-a", "--json", "--since", "7d"}, io.Discard)
	if err != nil || command.bead != "demo-a" || !command.json || command.Gamma != 0.2 || command.ReservePercent != 1 || command.Since != 7*24*time.Hour {
		t.Fatalf("command = %+v, %v", command, err)
	}
	for _, args := range []string{"", "demo-a demo-b", "demo-a --since 0d", "demo-a --gamma NaN", "demo-a --reserve-percent 0"} {
		if _, err := parseRoute(strings.Fields(args), io.Discard); err == nil {
			t.Errorf("%q was accepted", args)
		}
	}
}
