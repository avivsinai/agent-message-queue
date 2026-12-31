package board

import (
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Review #2006: after a lost response, a stale view must retry the identical
// saved request rather than silently suppressing its saved-result lookup.
func TestOwnerSendAllowsIdenticalRetryAfterSnapshotGoesStale(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to exercise the owner-send submit handler")
	}
	js, err := os.ReadFile("web/page.js")
	if err != nil {
		t.Fatal(err)
	}
	source := string(js)
	start := strings.Index(source, "var writeAuthority =")
	if start < 0 {
		t.Fatal("shared owner-action script start not found")
	}
	end := strings.Index(source[start:], "\n  // The Inbox answer controls start once")
	if end < 0 {
		t.Fatal("owner-send script block not found")
	}
	block := source[start : start+end]
	close := strings.LastIndex(block, "\n  }")
	if close < 0 {
		t.Fatal("owner-send script block has no closing brace")
	}
	block = block[:close] + "\n  globalThis.ownerSignature = signature;" + block[close:]
	block = freshScript(t) + block
	harness := `
const vm = require("vm");
const requests = [], submissions = [], store = new Map();
const button = {dataset:{}, setAttribute(){}, removeAttribute(){}};
const text = {value:"lost response"}, kind = {value:"todo"};
const output = {textContent:"", classList:{toggle(){}}};
const check = {hidden:true, querySelector(s){ return s === "input" ? {value:""} : {dataset:{}}; }};
const form = {dataset:{handle:"worker", session:"", ownerSendMaxBytes:"65536", ownerSendLimit:"64 KiB"},
  addEventListener(){}, closest(selector){return selector === "[data-owner-send-form]" ? this : null;},
  querySelector(s) { return {"[data-owner-send-text]":text, "[data-owner-send-kind]":kind, "button[type=submit]":button, ".owner-send-result":output, ".check-thread":check}[s]; },
  querySelectorAll(){return [button, text, kind];}};
const context = {writeAuthority:{}, writeToken:"t", storageKey:"test", confirmedAt:0, freshnessWindow:60,
  TextEncoder, Date:{now(){return 24*60*60*1000;}}, say(){},
  document:{getElementById(){return null;}, querySelectorAll(){return [form];}, querySelector(s){return s === "[data-write-token]" ? context.writeAuthority : null;}, addEventListener(name, fn){if(name === "submit") submissions.push(fn);}},
  window:{sessionStorage:{getItem(k){return store.get(k) || null;}, setItem(k,v){store.set(k,v);}, removeItem(k){store.delete(k);}}},
  async fetch(url, init){requests.push({url, init}); throw new Error("lost connection");}};
context.globalThis = context;
vm.createContext(context);
` + "vm.runInContext(" + strconv.Quote(block) + ", context);\n" + `
const id = "A-01234567-abcdef012345";
form.dataset.actionId = id;
form.dataset.draft = context.ownerSignature(form);
(async function(){
  const ownerSubmit = submissions.find(function(fn){return fn.toString().includes("form.dataset.ownerSendMaxBytes");});
  if (!ownerSubmit) throw new Error("owner-send submit listener not found");
  for (let i=0; i<2; i++) { await ownerSubmit({target:form, preventDefault(){}}); }
  if (requests.length !== 2) throw new Error("stale identical retries made " + requests.length + " requests, want 2");
  if (form.dataset.actionId !== id) throw new Error("a lost response lost the action id");
  for (const request of requests) {
    const payload = JSON.parse(request.init.body);
    if (payload.action_id !== id || payload.text !== text.value || payload.kind !== kind.value) throw new Error("retry changed its saved request");
  }
  kind.value = "question";
  await ownerSubmit({target:form, preventDefault(){}});
  if (requests.length !== 2) throw new Error("a changed stale draft bypassed freshness");
  if (form.dataset.actionId) throw new Error("a changed draft borrowed the saved action id");
  // Review finding: an out-of-date page said "Update the published board",
  // but the page has no such control and its update waits while you work.
  if (output.textContent !== "Reload the page before sending. The page keeps your draft.") throw new Error("a changed stale draft says " + JSON.stringify(output.textContent));
})().catch(function(err){console.error(err);process.exit(1);});
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(harness)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("stale identical owner-send retry: %v\n%s", err, out)
	}
}

func TestOwnerSendPageOnlyBaseSeatForms(t *testing.T) {
	mixed := Model{BaseRoot: "/authenticated/base", GeneratedAt: time.Now(), PublishedAt: time.Now(), Stations: []Station{{Handle: "worker"}, {Session: "source", Handle: "worker"}}}
	floor := buildFloorPage(mixed, mixed.GeneratedAt, mixed.FlowCards())
	if len(floor.Sessions) != 2 || !floor.Sessions[0].Stations[0].OwnerSend || floor.Sessions[1].Stations[0].OwnerSend {
		t.Fatalf("computed owner-send eligibility: %+v", floor.Sessions)
	}
	// Only a project without named sessions has base seats on Teams.
	model := Model{BaseRoot: "/authenticated/base", GeneratedAt: time.Now(), PublishedAt: time.Now(), Stations: []Station{{Handle: "worker"}}}
	var live strings.Builder
	if err := writeLiveHTML(&live, model, "fixture-authority", ""); err != nil {
		t.Fatal(err)
	}
	page := live.String()
	if strings.Count(page, "<form data-owner-send-form") != 1 {
		t.Fatal("base seat did not get the only live form")
	}
	for _, want := range []string{`data-session=""`, `data-handle="worker"`} {
		if !strings.Contains(page, want) {
			t.Errorf("live page lacks %q", want)
		}
	}
	// The board sends this message itself, so the page offers no command.
	if strings.Contains(page, "amq send --me user --to worker --body -") || strings.Contains(page, "/authenticated/base") {
		t.Fatal("live page offered a command or exposed a root next to its own send form")
	}
	var unauthenticated strings.Builder
	if err := WriteLiveHTML(&unauthenticated, model); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(unauthenticated.String(), "<form data-owner-send-form") {
		t.Fatal("page without write authority rendered a send form")
	}
	var static strings.Builder
	if err := WriteHTML(&static, model, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(static.String(), "<form data-owner-send-form") || !strings.Contains(static.String(), "amq_context=") || !strings.Contains(static.String(), `amq send --me user --to worker --body -)"`) || !strings.Contains(static.String(), `aria-label="Copy command: message worker">Copy command</button>`) {
		t.Fatal("static page lost its copy-only fallback or gained live authority")
	}
	if strings.Contains(static.String(), "/authenticated/base") || strings.Contains(static.String(), "# Run from the project folder") {
		t.Fatal("static page exposed a root or mixed display text into the command")
	}
	live.Reset()
	if err := writeLiveHTML(&live, mixed, "fixture-authority", ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(live.String(), "<form data-owner-send-form") || strings.Contains(live.String(), `<article class="card team-other-seat"`) {
		t.Fatal("a base compatibility mailbox is on Teams as a seat on no team")
	}
}

// A base-root mailbox whose handle also exists in a named session is a
// compatibility mailbox, not a seat (amq who calls it mailbox only): Teams
// does not list it under Not on a team. A base-root handle that no named
// session has is a real seat and keeps its message form, in its List panel.
func TestTeamsLeavesOutBaseCompatibilityMailboxes(t *testing.T) {
	now := time.Now()
	for _, row := range []struct {
		name  string
		model Model
		want  []string
	}{
		{"base root only", Model{Stations: []Station{{Handle: "lead"}}}, []string{"lead"}},
		{"same handle in a named session", Model{Stations: []Station{{Handle: "lead"}, {Session: "alpha", Handle: "lead"}}}, nil},
		{"same handle in the roster only", Model{Stations: []Station{{Handle: "lead"}}, Roster: []RosterSession{{Session: "alpha", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "alpha", Handle: "lead"}}}}}}, nil},
		{"other handle in a named session", Model{Stations: []Station{{Handle: "lead"}, {Session: "alpha", Handle: "alpha-lead"}}}, []string{"lead"}},
		{"named session in the roster with no such handle", Model{Stations: []Station{{Handle: "lead"}}, Roster: []RosterSession{{Session: "alpha"}}}, []string{"lead"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.model.BaseRoot, row.model.GeneratedAt, row.model.PublishedAt = "/authenticated/base", now, now
			page := buildTeamHTMLViewPage(row.model)
			var got []string
			for _, seat := range page.OwnerSeats {
				got = append(got, seat.Handle)
			}
			for _, listed := range page.ListRows {
				if listed.NoTeam && listed.OwnerSend {
					got = append(got, listed.Handle)
				}
			}
			if strings.Join(got, ",") != strings.Join(row.want, ",") {
				t.Fatalf("Not on a team = %v, want %v", got, row.want)
			}
		})
	}
}

// A coordinator launched in the base root is a real seat even when the
// project has named sessions: Teams keeps its message form and its List row.
// So does a base-root lead with unread mail when no named session has a lead
// handle. The base-root mailbox AMQ keeps for a session's coder is not a seat.
func TestTeamsKeepsBaseRootCoordinatorAndHidesCompatibilityMailbox(t *testing.T) {
	root := t.TempDir()
	writeTeamRecordAt(t, root, "alpha", "", "2026-12-01T09:00:00Z")
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	m := Model{BaseRoot: root, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), Roster: []RosterSession{
		{Session: "", Agents: []RosterAgent{
			{RosterEntry: RosterEntry{Session: "", Handle: "boss", Role: "coordinator", Model: "provider/model", ValidHandle: true, Counted: true, UnreadCount: 1, EligibleCount: 1, OldestEligibleUnreadAgeSeconds: 60}},
			{RosterEntry: RosterEntry{Session: "", Handle: "lead", ValidHandle: true, Counted: true, UnreadCount: 1, EligibleCount: 1, OldestEligibleUnreadAgeSeconds: 60}},
			{RosterEntry: RosterEntry{Session: "", Handle: "coder", ValidHandle: true, Counted: true, LastSentAt: now.Add(-time.Minute)}},
			{RosterEntry: RosterEntry{Session: "", Handle: "helper", ValidHandle: true, Counted: true, UnreadCount: 3, EligibleCount: 3, OldestEligibleUnreadAgeSeconds: 60}},
		}},
		{Session: "alpha", Agents: []RosterAgent{
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "alpha-lead", Role: "lead", ValidHandle: true, Counted: true, UnreadCount: 1, EligibleCount: 1, OldestEligibleUnreadAgeSeconds: 60}},
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "coder", Role: "coder", ValidHandle: true, Counted: true}},
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "helper", Role: "coder", ValidHandle: true, Counted: true}},
		}},
	}}
	buildFloor(&m, now, m.Config, now, "")
	(Snapshot{BaseRoot: root}).fillTeam(&m)
	onFloor := map[string]bool{}
	for _, station := range m.Stations {
		onFloor[station.Session+"/"+station.Handle] = true
	}
	if !onFloor["/boss"] || !onFloor["/lead"] || !onFloor["/coder"] || !onFloor["/helper"] {
		t.Fatalf("the four base-root mailboxes must be stations for this check: %v", onFloor)
	}
	page := buildTeamHTMLViewPage(m)
	var seats []string
	for _, seat := range page.OwnerSeats {
		seats = append(seats, seat.Handle)
	}
	// Review finding: the lead showed twice, as a card and in its List panel.
	// A seat on no team has one place, its List panel. Only the coordinator,
	// which the List shows as the coordinator, keeps a card.
	if strings.Join(seats, ",") != "boss" {
		t.Fatalf("message cards = %v, want only the base-root coordinator", seats)
	}
	var listed []string
	for _, row := range page.ListRows {
		if row.Session == "" {
			listed = append(listed, row.Handle)
		}
	}
	// Review finding: a base-root mailbox whose handle is also in a named
	// session was hidden even with unread mail, so Teams lost the seat that
	// Health pointed to. Only an empty one (coder) is left out.
	slices.Sort(listed)
	if strings.Join(listed, ",") != "boss,helper,lead" {
		t.Fatalf("base-root List rows = %v, want the coordinator, the lead and the mailbox with unread mail", listed)
	}
	var live strings.Builder
	if err := writeLiveHTML(&live, m, "fixture-authority", ""); err != nil {
		t.Fatal(err)
	}
	forms := regexp.MustCompile(`<form data-owner-send-form[^>]*>`).FindAllString(live.String(), -1)
	var handles []string
	for _, form := range forms {
		if strings.Contains(form, `data-session=""`) {
			handles = append(handles, regexp.MustCompile(`data-handle="([^"]*)"`).FindStringSubmatch(form)[1])
		}
	}
	slices.Sort(handles)
	if strings.Join(handles, ",") != "boss,helper,lead" {
		t.Fatalf("base-root message forms = %v, want the coordinator and the seats with unread mail", handles)
	}
	// Review finding: the card of the coordinator stood under "Not on a
	// team", while the List says All teams for it and the summary counts
	// other agents as not on a team.
	if !strings.Contains(live.String(), `<h2 class="list-heading" id="team-other-seats-heading">Coordinator</h2>`) {
		t.Error("the card of the coordinator is not under the heading Coordinator")
	}
	panel := sourceBlock(t, live.String(), `data-org-detail="/lead"`, "</aside>")
	if !strings.Contains(panel, `<form data-owner-send-form`) || strings.Contains(panel, "Copy command: message lead") || strings.Contains(live.String(), `<article class="card team-other-seat" aria-label="lead"`) {
		t.Fatalf("the lead is not in one place with its message form: %s", panel)
	}
}
