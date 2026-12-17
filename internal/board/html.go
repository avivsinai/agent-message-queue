package board

import (
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"html/template"
	"io"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The page files are named one by one, so nothing else under web/ (product
// and design records, review captures) is ever embedded or served.
var (
	//go:embed web/page.html
	pageHTML string
	//go:embed web/views/*.html
	viewTemplates embed.FS
	//go:embed web/page.css
	basePageCSS string
	//go:embed web/coders.css
	codersCSS string
	//go:embed web/page.js
	basePageJS string
	//go:embed web/signoff.js
	signoffJS string
)

var (
	pageCSS = basePageCSS + "\n" + teamCSS + "\n" + teamOrgCSS + "\n" + codersCSS + "\n" + inboxCSS
	pageJS  = signoffJS + "\n" + basePageJS + "\n" + teamJS + "\n" + teamOrgJS + "\n" + inboxJS
)

var pageTemplate = sync.OnceValue(loadPageTemplate)

func loadPageTemplate() *template.Template {
	funcs := template.FuncMap{
		"stripArgs": stripArgs, "coverageArgs": coverageArgs, "projectSetWhy": projectSetWhy, "projectTitle": projectTitle,
		"projectPieceSummary": projectPieceSummary, "projectPieceNote": projectPieceNote,
		"projectPieceLink": projectPieceLink, "projectPieceLinkTitle": projectPieceLinkTitle, "projectAreaMeta": projectAreaMeta,
		"projectTeamsIn": projectTeamsIn,
		"projectOtherTeams": func(set *ProjectSet) []ProjectTeam {
			teams, _ := projectOtherTeams(set)
			return teams
		}, "projectOtherTeamsUnknown": projectOtherTeamsUnknown,
		"projectTeamLink": projectTeamLink,

		"roadmapColumns": roadmapColumns,
		"roadmapColspan": roadmapColspan, "roadmapPieceNote": roadmapPieceNote,
		"roadmapHasPieces": roadmapHasPieces, "roadmapHasUnreachableRecord": roadmapHasUnreachableRecord,
		"dispatchWorkArgs": dispatchWorkArgs, "observedModelText": observedModelText,
	}
	for name, fn := range teamPageFuncs {
		funcs[name] = fn
	}
	t := template.Must(template.New("page").Funcs(funcs).Parse(pageHTML))
	return template.Must(t.ParseFS(viewTemplates, "web/views/*.html"))
}

// stripCall is one strip's template input: its unique heading id and where
// its commands sit.
type stripCall struct {
	ID string
	S  pageStrip
	// Shown contains context only. Owner corrections remain in Details.
	Shown []Action
}

func stripArgs(bay string, s pageStrip) stripCall {
	sum := sha256.Sum256([]byte(s.Key))
	c := stripCall{ID: "item-" + bay + "-" + base64.RawURLEncoding.EncodeToString(sum[:12]), S: s}
	for _, action := range s.Actions {
		if action.IsContext() {
			c.Shown = []Action{action}
			break
		}
	}
	return c
}

// pageCSP allows only the page's own stylesheet and script, by hash, so no
// markup that reached the page could run or restyle it.
var boardPageCSS = pageCSS

var pageCSP = "default-src 'none'; script-src 'sha256-" + sha256Base64(pageJS) +
	"'; style-src 'sha256-" + sha256Base64(boardPageCSS) +
	"'; img-src data:; base-uri 'none'; form-action 'none'"

// liveCSP is pageCSP plus fetches back to the serving origin, which the live
// page needs to read pane.json and press refresh.
var liveCSP = pageCSP + "; connect-src 'self'"

func sha256Base64(s string) string {
	sum := sha256.Sum256([]byte(s))
	return base64.StdEncoding.EncodeToString(sum[:])
}

// WriteHTML renders the model as one static page. html/template escapes
// every value for its context; the model is also embedded once as JSON for
// scripts that read it. regenerate is the command line the footer offers.
func WriteHTML(w io.Writer, m Model, regenerate string) error {
	m = publicPathModel(m)
	return writePage(w, m, buildPage(m, regenerate), viewsForConfig(m.Config), pageTemplate())
}

// WriteLiveHTML renders the page `amq-board serve` serves: the same page,
// which also reads pane.json from its own origin and reloads when a newer
// model exists, and offers refresh instead of a regenerate command.
// The live page follows pane.json's stale flag and local publication age on
// polls; its local clock keeps applying liveness_window between those polls.
func WriteLiveHTML(w io.Writer, m Model) error {
	return writeLiveHTML(w, m, "", "")
}

func writeLiveHTML(w io.Writer, m Model, token, answerNotice string) error {
	m = publicPathModel(m)
	p := buildPage(m, "")
	p.WriteToken = token
	p.Inbox = buildInboxPageWithToken(m.Inbox, m.GeneratedAt, token)
	p.AnswerNotice = answerNotice
	p.Live, p.CSP = true, liveCSP
	return writePage(w, m, p, viewsForConfig(m.Config), pageTemplate())
}

type pageData struct {
	WriteToken               string
	AnswerLimit              string
	AnswerNotice             string
	AnswerHoldMS             int64
	OwnerSendMaxBytes        int
	Model                    pageModel
	Stale                    bool
	StaleText                string
	FreshnessWindow          int64
	CSS                      template.CSS
	JS                       template.JS
	CSP                      string
	Project                  string
	Health                   string
	PasskeyText              string
	Generated                string
	Confirmed                string
	Clock                    string
	Sessions                 string
	Fleet                    string
	Sources                  []pageSource
	Limits                   []pageLimit
	Waiting                  pageBay
	Bays                     []pageBay
	Roster                   []pageSession
	RosterNote               string
	Regenerate               string
	Version                  string
	Dir                      string
	Live                     bool
	TaskChoices              []pageTaskChoice
	DefaultView              string
	BrandView                string
	Navigation               string
	Appearance               string
	PageSet                  bool
	NewTeamHook, TeamsHook   bool
	TeamLinks                []teamNavigationLink
	PrimaryNav, SecondaryNav []viewLink
	views                    map[string]bool
	Inbox                    pageInbox
	live                     map[[2]string]string

	// QuietRoster holds the sessions with no seat that has a live wake or
	// recent presence; the Agents view folds them after the others under
	// QuietTitle.
	QuietRoster []pageSession
	QuietTitle  string
}

type pageTaskChoice struct{ ID, Title, Label string }

// HasView reports whether this render contains a linked HTML section.
func (p pageData) HasView(id string) bool {
	return p.views[id]
}

// pageModel is the part of the model the page script reads: publication
// identity and the attachable tasks. Message bodies and evidence stay in
// --json and model.json, so the page size does not grow with history.
type pageModel struct {
	Newteam     NewTeamView       `json:"newteam"`
	Inbox       pageOwnerInbox    `json:"inbox"`
	TeamOrg     *TeamOrgPage      `json:"team_org,omitempty"`
	Dir         string            `json:"dir"`
	GeneratedAt time.Time         `json:"generated_at"`
	PublishedAt time.Time         `json:"published_at,omitempty"`
	ConfirmedAt time.Time         `json:"confirmed_at,omitzero"`
	Generation  uint64            `json:"generation,omitempty"`
	Overlay     string            `json:"overlay_revision,omitempty"`
	Redirects   map[string]string `json:"redirects"`
	Catalogue   []pageTask        `json:"catalogue"`
}

type pageOwnerInbox struct {
	Count   int               `json:"count"`
	Notices []pageOwnerNotice `json:"notices,omitempty"`
}

type pageOwnerNotice struct {
	ID   string `json:"id"`
	Link string `json:"link"`
}

type pageTask struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	State      State  `json:"recorded_state,omitempty"`
	Cancelled  bool   `json:"cancelled"`
	Historical bool   `json:"historical"`
}

func passkeyText(m Model) string {
	if m.Passkey == nil || m.Passkey.State != "ready" {
		return ""
	}
	status := *m.Passkey
	if status.State == "ready" {
		fingerprint := status.Fingerprint
		if len(fingerprint) > 16 {
			fingerprint = fingerprint[:16]
		}
		return "Passkey ready · " + fingerprint + " · registered " + status.RegisteredAt
	}
	return "Passkey " + status.State + " · " + status.Detail
}

func staleText(m Model) string {
	if !m.Stale {
		return ""
	}
	return StalenessText(m)
}

func confirmationTime(m Model) time.Time {
	if m.ConfirmedAt.IsZero() {
		return m.PublishedAt
	}
	return m.ConfirmedAt
}

func buildPageModel(m Model) pageModel {
	pm := pageModel{Dir: projectLabel(m.Project, m.Dir), GeneratedAt: m.GeneratedAt, PublishedAt: m.PublishedAt, ConfirmedAt: m.ConfirmedAt, Generation: m.Generation, Overlay: m.OverlayRevision, Redirects: m.Redirects, Catalogue: []pageTask{}, Newteam: newTeam(m.Config.TeamRoots, m.Roster), TeamOrg: m.TeamPage.Org, Inbox: buildPageOwnerInbox(m.Inbox, m.GeneratedAt)}
	seen := map[string]bool{}
	for _, task := range m.Catalogue {
		seen[task.ID] = true
		pm.Catalogue = append(pm.Catalogue, pageTask{ID: task.ID, Title: task.Title, State: task.State, Cancelled: task.Cancelled, Historical: task.Historical})
	}
	cards := append([]Card(nil), m.Historical...)
	for _, column := range m.Columns {
		cards = append(cards, column.Cards...)
	}
	for _, card := range cards {
		if !seen[card.ID] {
			seen[card.ID] = true
			pm.Catalogue = append(pm.Catalogue, pageTask{ID: card.ID, Title: card.Title, Cancelled: card.Cancelled, Historical: card.Historical})
		}
	}
	return pm
}

func buildPageOwnerInbox(inbox Inbox, now time.Time) pageOwnerInbox {
	rendered := buildInboxPage(inbox, now)
	out := pageOwnerInbox{Count: rendered.Count}
	for _, item := range inbox.Items[:min(len(inbox.Items), viewLimit)] {
		if !item.Blocking {
			continue
		}
		out.Notices = append(out.Notices, pageOwnerNotice{ID: inboxAnchor(item.ID), Link: "#" + rendered.link(item.ID)})
	}
	return out
}

// pageGap is one source the view rests on that is not fully read: its name,
// a plain status (read failed, unavailable, or partly read), and its reason
// in the source's own words, which the Sources view and text show.
// Steps are the owner steps the board detects in the source's reasons.
// NoStep is set only when the board knows no owner step exists: the read
// ran, its gaps are records the source could not assess, and none of them
// is a condition the owner can act on.
type pageGap struct {
	Name, Status, Gap string
	Steps             []ownerStep
	NoStep            bool
}

// pageGaps are the sources a view rests on that were not fully read.
type pageGaps []pageGap

type pageCoverage struct {
	Gaps        pageGaps
	SourcesLink bool
}

func coverageArgs(gaps pageGaps, sourcesLink bool) pageCoverage {
	return pageCoverage{Gaps: gaps, SourcesLink: sourcesLink}
}

// NothingToDo reports that the board knows no gap has an owner step.
func (gs pageGaps) NothingToDo() bool {
	for _, g := range gs {
		if !g.NoStep {
			return false
		}
	}
	return len(gs) > 0
}

// sourceGap names what a source did not read. Its reason is never empty: a
// failed read gives its error, a partial read its coverage gap.
func sourceGap(s SourceView) pageGap {
	g := pageGap{Name: clean(s.Name), Status: "partly read"}
	g.Steps, g.NoStep = ownerSteps(s)
	var parts []string
	if s.Status == StatusDegraded || s.Status == StatusUnavailable {
		g.Status = "read failed"
		if s.Status == StatusUnavailable {
			g.Status = "unavailable"
		}
		if s.Detail != "" {
			parts = append(parts, s.Detail)
		}
	}
	if s.Partial && s.Coverage.Detail != "" && s.Coverage.Detail != s.Detail {
		parts = append(parts, s.Coverage.Detail)
	}
	if len(parts) == 0 {
		parts = append(parts, "not every record assessed")
	}
	g.Gap = clean(strings.Join(parts, "; "))
	return g
}

type pageSource struct {
	Name, Status, Age, Detail, Gap, Scope string
	Partial                               bool
}

type pageLimit struct {
	Account, Limits, Other string
	Reached                bool
}

type pageBay struct {
	ID, Title, Empty string
	Gates            []string
	Strips           []pageStrip
}

type pageStrip struct {
	Key, State, AgeLabel string
	TaskID               string
	AttachKey            string
	Kind, ID, Title      string
	// Prefix is a conventional-commit type(scope) cut from the title, so the
	// title starts with its noun.
	Prefix string
	// Summary is the card's one sentence. Why is the reason a row shows
	// after it, empty when a summary stands in for a reason that only
	// restates the state.
	Summary, Why          string
	Refs                  []string
	Reason, Since         string
	SinceAt               string
	Checked               string
	Owner                 string
	Owners                []pageOwner
	People                []string
	Marks                 []string
	Cocked                bool
	Related               []string
	AskCount, Asks        string
	AskAction             *Action
	Description, Notes    string
	Evidence              []pageEvidence
	Actions               []Action
	HasDetail             bool
	ReasonField, Priority string
	// Flow card facts. Anchor is the Inbox row the Flow attention line links to.
	Stage, StageID, StageAge, PR, CI, CIText, NamesBead, Anchor string
	// Facts is the card's facts line, one entry per forge member : "PR #1664 ● CI green".
	Facts []string
	// PartOf is the child card's epic line (bead
	// ruling 3): "Part of: <title> (<d> of <t>
	// done)". Empty when the card is no epic child.
	PartOf string
	// Opened is an open pull request's age ("open 30d"); CardAge is the age
	// a card face shows: time in stage, else Opened.
	Opened, CardAge string
	// Waited is how long a card that needs the owner has waited: since its
	// reason, else since it entered its stage.
	Waited   string
	NeedsYou bool
	// Door carries one-way when the card's authority bead cannot be undone:
	// the card shows the written One-way door mark with the drawn door glyph.
	Door string
	// MissingBeadFacts names the bead-minimum parts the card lacks (the
	// plain line, an owner, the door). A note in the side sheet, never a
	// floor problem.
	MissingBeadFacts []string
}

// pageOwner is one owner as a card face names it: the name alone, with
// Unmapped kept for assistive text and Details.
type pageOwner struct {
	Name     string
	Unmapped bool
}

type pageEvidence struct {
	Source, Field, Value, Text, Age, URL string
}

type pageSession struct {
	Name   string
	Agents []pageAgent
	Quiet  []string
	Note   string
}

// seen reports whether a seat of the session has a live wake or recent
// presence.
func (ps pageSession) seen() bool {
	for _, a := range ps.Agents {
		if a.Liveness == "live" || a.Liveness == "recent" {
			return true
		}
	}
	return false
}

type pageAgent struct {
	Handle, Liveness, Counts, Usage, Context string
	Human, Invalid, Limited                  bool
	Action                                   *Action
	Split                                    []string
}

func buildPage(m Model, regenerate string) pageData {
	// The initial page and the client timer read the same publication-age rule.
	m.Stale = m.Stale || CheckFreshnessAt(Snapshot{Generation: m.Generation, PublishedAt: m.PublishedAt}, m.Config, m.GeneratedAt, m.freshness) != nil
	now := m.GeneratedAt
	published := m.PublishedAt
	generated, confirmed, clock := "", "", "unknown time"
	if !published.IsZero() {
		generated = published.Format(time.RFC3339)
		confirmed = confirmationTime(m).Format(time.RFC3339)
		clock = published.Local().Format("Jan 2, 15:04 MST")
	}
	project := projectLabel(m.Project, m.Dir)
	displayTitle := clean(project)
	if m.Config.DisplayTitle != "" {
		displayTitle = clean(m.Config.DisplayTitle)
	}
	p := pageData{
		AnswerLimit:       answerTextLimit(),
		AnswerHoldMS:      int64(m.Config.AnswerHold / time.Millisecond),
		OwnerSendMaxBytes: answerTextMaxBytes,
		Model:             buildPageModel(m),
		Stale:             m.Stale,
		// The one header prints the model's verdict or the same age verdict
		// the page timer derives.
		StaleText:       staleText(m),
		FreshnessWindow: int64(FreshnessWindow(m.Config) / time.Second),
		CSS:             template.CSS(boardPageCSS),
		JS:              template.JS(pageJS),
		CSP:             pageCSP,
		Project:         displayTitle,
		Health:          HealthLine(m, now),
		PasskeyText:     passkeyText(m),
		Generated:       generated,
		Confirmed:       confirmed,
		Clock:           clock,
		Sessions:        pluralize(len(m.Sessions), "session"),
		RosterNote:      clean(m.RosterNote),
		Regenerate:      regenerate,
		Version:         clean(m.Version),
		Dir:             project,
		Appearance:      m.Config.Appearance,
	}
	if hasControl(regenerate) {
		// A line with a control character would not paste as one command.
		p.Regenerate = ""
	}
	if m.Usage != nil && len(m.Usage.Fleet) > 0 {
		p.Fleet = clean(spendLine(m.Usage.Fleet, now, false))
		for _, a := range m.Usage.Accounts {
			other := ""
			if a.OtherSessions > 0 {
				other = "other sessions (" + otherCount(a) + "): " + spendLine(a.Other, now, false)
			}
			if a.Detail != "" {
				other = strings.TrimPrefix(other+" · "+a.Detail, " · ")
			}
			p.Limits = append(p.Limits, pageLimit{
				Account: accountName(a.Key), Limits: clean(limitsLine(a.Limits, now, a.Harness)),
				Other: clean(other), Reached: reachedLimit(a.Limits) != nil,
			})
		}
	}
	for _, s := range m.Sources {
		ps := pageSource{Name: clean(s.Name), Status: string(s.Status), Partial: s.Partial, Scope: clean(s.Coverage.Scope)}
		if !s.ObservedAt.IsZero() {
			ps.Age = age(now.Sub(s.ObservedAt))
		}
		if s.Status == StatusDegraded || s.Status == StatusUnavailable {
			ps.Detail = clean(s.Detail)
			if ps.Detail == "" && !s.Partial {
				ps.Detail = sourceGap(s).Gap
			}
		}
		if s.Partial {
			// The visible Gap summarizes unbound lists; the unchanged
			// identity and home belong in its disclosure, not in both places.
			detail := clean(s.Coverage.Detail)
			unbound := 0
			for _, part := range strings.Split(s.Coverage.Detail, "; ") {
				if strings.HasPrefix(part, unboundClaudeListPrefix) {
					unbound++
				}
			}
			if unbound > 0 {
				ps.Detail = detail
				word := "task lists"
				if unbound == 1 {
					word = "task list"
				}
				ps.Gap = strconv.Itoa(unbound) + " unbound native " + word
			}
			if ps.Gap == "" {
				ps.Gap = detail
			}
		}
		p.Sources = append(p.Sources, ps)
	}

	live := map[[2]string]string{}
	for _, rs := range m.Roster {
		for _, a := range append(append([]RosterAgent{}, rs.Agents...), rs.Quiet...) {
			live[[2]string{a.Session, a.Handle}] = a.Liveness
		}
	}
	for _, c := range m.Columns {
		bay := pageBay{ID: string(c.ID), Title: c.Title, Empty: clean(c.Empty)}
		for _, card := range c.Cards {
			bay.Strips = append(bay.Strips, buildStrip(card, now, live))
		}
		if c.ID == ColumnWaiting {
			for _, g := range m.Gates {
				bay.Gates = append(bay.Gates, clean(sessionLabel(g.Session))+": "+pluralize(g.OpenCount, "unread message")+" for user, oldest "+age(seconds(g.OldestAgeSeconds)))
			}
			p.Waiting = bay
			continue
		}
		p.Bays = append(p.Bays, bay)
	}
	for _, rs := range m.Roster {
		ps := buildSession(rs, now)
		if ps.seen() {
			p.Roster = append(p.Roster, ps)
		} else {
			p.QuietRoster = append(p.QuietRoster, ps)
		}
	}
	if len(p.QuietRoster) > 0 {
		p.QuietTitle = pluralize(len(p.QuietRoster), "session") + " without recent presence"
	}
	p.live = live
	p.Inbox = buildInboxPage(m.Inbox, now)
	seen := map[string]bool{}
	addTask := func(id, title string) {
		if id == "" || seen[id] || hasControl(id) {
			return
		}
		seen[id] = true
		title = clean(title)
		p.TaskChoices = append(p.TaskChoices, pageTaskChoice{ID: id, Title: title, Label: title + " [" + id + "]"})
	}
	for _, task := range m.Catalogue {
		addTask(task.ID, task.Title)
	}
	for _, column := range m.Columns {
		for _, card := range column.Cards {
			addTask(card.ID, card.Title)
		}
	}
	for _, card := range m.Historical {
		addTask(card.ID, card.Title)
	}
	sort.Slice(p.TaskChoices, func(i, j int) bool {
		if p.TaskChoices[i].Title != p.TaskChoices[j].Title {
			return p.TaskChoices[i].Title < p.TaskChoices[j].Title
		}
		return p.TaskChoices[i].ID < p.TaskChoices[j].ID
	})
	return p
}

func buildStrip(c Card, now time.Time, live map[[2]string]string) pageStrip {
	s := pageStrip{TaskID: c.ID, Key: c.ID, Title: clean(c.Title), Reason: clean(c.Reason.Text), ReasonField: clean(c.Reason.Field), State: c.Column.Title(), AgeLabel: "State recorded", Summary: clean(c.Summary)}
	if s.Title == "" {
		s.Title = clean(c.ID)
	}
	s.Prefix, s.Title = commitPrefix(s.Title)
	s.Why = s.Reason
	if s.Summary != "" && restatesState(c) {
		s.Why = ""
	}
	placing := Item{Ref: Ref{Kind: c.ID}}
	if len(c.Items) > 0 {
		placing = c.Items[0]
	}
	for _, it := range c.Items {
		if it.Ref.String() == c.ID {
			placing = it
			break
		}
	}
	s.Kind, s.ID = refCell(placing)
	switch placing.Ref.Kind {
	case RefBead:
		if c.Column == ColumnUnclaimed {
			s.AgeLabel = "Tracker updated"
		}
	case RefObligation:
		s.AgeLabel = "Requested"
	}
	if c.Column == ColumnInFlight && placing.Ref.Kind != RefBead {
		s.State = "Declared work"
	}
	if placing.Source == "codex-goals" {
		s.State, s.AgeLabel = "Declared goal", "Goal updated"
	}
	if c.Historical {
		s.State = clean(c.HistoryStatus)
		if s.State == "" {
			s.State = "Historical; not reported"
		}
	}
	for _, it := range c.Items {
		s.Refs = append(s.Refs, clean(it.Source+" · "+refLabel(it)))
		for _, e := range it.Evidence {
			if e.Field == "priority" && s.Priority == "" {
				s.Priority = clean(e.Value)
			}
		}
	}
	s.Since = "unknown"
	if !c.Reason.Since.IsZero() {
		s.Since = age(now.Sub(c.Reason.Since))
		s.SinceAt = c.Reason.Since.Format(time.RFC3339)
	}
	if !c.SourceObservedAt.IsZero() {
		s.Checked = clean(c.ReasonSource) + " checked " + age(now.Sub(c.SourceObservedAt)) + " ago"
	}
	switch {
	case len(c.Owners) == 0:
		s.Owner = "no owner"
	default:
		var names []string
		for _, o := range c.Owners {
			names = append(names, personWords(o))
		}
		s.Owner = clean(strings.Join(names, ", "))
	}
	s.Owners = faceOwners(c.Owners)
	for _, o := range c.WaitsOn {
		if owns(c.Owners, o) {
			continue
		}
		s.People = append(s.People, clean("waits on "+ownerLabel(o, nil)))
	}
	if c.Requester != nil {
		s.People = append(s.People, clean("requested by "+ownerLabel(*c.Requester, nil)))
	}
	for _, mk := range c.Marks {
		s.Marks = append(s.Marks, clean(mk))
		if mk == "stale" || mk == "owners disagree" {
			s.Cocked = true
		}
	}
	others, asks := splitRelated(c.Related)
	for _, t := range others {
		s.Related = append(s.Related, clean(tokenLabel(t)))
	}
	if len(asks) > 0 {
		s.AskCount = pluralize(len(asks), "related request")
		s.Asks = clean(askSummary(asks))
		s.AskAction = asks[0].Action
		s.HasDetail = true
	}
	for _, alias := range c.Aliases {
		s.Related = append(s.Related, clean(alias))
	}
	var ev []pageEvidence
	type dated struct {
		at time.Time
		e  pageEvidence
	}
	var all []dated
	for _, it := range c.Items {
		for _, e := range it.Evidence {
			// The card's first item is its authority; its prose names the card.
			switch e.Field {
			case FieldDescription:
				if s.Description == "" {
					s.Description = quoteText(e.Text)
				}
				continue
			case FieldNotes:
				if s.Notes == "" {
					s.Notes = quoteText(e.Text)
				}
				continue
			case FieldSummary:
				// The summary sentence is on the face; its source prose
				// stays in --json.
				continue
			}
			pe := pageEvidence{Source: clean(it.Source), Field: clean(e.Field), Value: clean(e.Value), Text: clean(e.Text), URL: httpsOnly(e.URL)}
			if !e.At.IsZero() {
				pe.Age = age(now.Sub(e.At)) + " ago"
			}
			all = append(all, dated{e.At, pe})
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].at.After(all[j].at) })
	for _, d := range all {
		ev = append(ev, d.e)
	}
	for _, attachment := range c.Attachments {
		status := "attached " + attachment.Message.Kind
		if attachment.Cancelled {
			status += " (owner cancelled action)"
		}
		ev = append(ev, pageEvidence{Source: "amq", Field: status, Value: clean(attachment.Message.Key), Text: cleanTitle(attachment.Message.Subject)})
	}
	for _, attachment := range c.ModelAttachments {
		ev = append(ev, pageEvidence{Source: "amq", Field: "owner-adopted " + clean(attachment.Role), Value: clean(attachment.Unit.MessageKey), Text: quoteText(attachment.Unit.Quote)})
	}
	s.Evidence = ev
	s.Actions = c.Actions

	s.HasDetail = s.HasDetail || s.Description != "" || s.Notes != "" || len(s.Evidence) > 0 || len(s.Related) > 0 || len(s.Refs) > 1 || len(s.Actions) > 0
	return s
}

// commitTypes are the conventional-commit types a title prefix may name.
var commitTypes = map[string]bool{"feat": true, "fix": true, "chore": true, "docs": true, "refactor": true, "perf": true, "test": true, "build": true, "ci": true, "style": true, "revert": true}

// commitPrefix splits a conventional-commit "type(scope)!: " prefix from a
// title. A title that is only the prefix, or whose prefix names no known
// type, is returned whole.
func commitPrefix(title string) (string, string) {
	head, rest, ok := strings.Cut(title, ": ")
	rest = strings.TrimSpace(rest)
	if !ok || rest == "" {
		return "", title
	}
	kind := strings.TrimSuffix(head, "!")
	if open := strings.IndexByte(kind, '('); open >= 0 {
		scope := kind[open+1:]
		if !strings.HasSuffix(scope, ")") || len(scope) < 2 || strings.ContainsAny(scope[:len(scope)-1], "() \t") {
			return "", title
		}
		kind = kind[:open]
	}
	if !commitTypes[kind] {
		return "", title
	}
	return head, sentenceCase(rest)
}

// sentenceCase capitalizes a description whose first word is a plain
// lowercase word; a first word with digits, dots, or dashes is an identifier
// and keeps its case.
func sentenceCase(s string) string {
	word, _, _ := strings.Cut(s, " ")
	for _, r := range word {
		if r < 'a' || r > 'z' {
			return s
		}
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// restatesState reports whether a card's reason is only its tracker's status
// word, which the state already says: a status or state field whose text
// names no related record.
func restatesState(c Card) bool {
	if c.Reason.Field != "status" && c.Reason.Field != "state" {
		return false
	}
	for _, t := range c.Related {
		if t.Ref.ID != "" && strings.Contains(c.Reason.Text, t.Ref.ID) {
			return false
		}
	}
	return true
}

// faceOwners names owners for a card face: a person or agent by name, and an
// unmapped tracker assignee by its tracker name, marked unmapped. A
// contributor is a person, so it reads "contributor" with no mark.
func faceOwners(owners []Owner) []pageOwner {
	if len(owners) == 0 {
		return []pageOwner{{Name: "no owner"}}
	}
	var out []pageOwner
	for _, o := range owners {
		if o.Kind == OwnerUnmapped {
			out = append(out, pageOwner{Name: clean(o.Display), Unmapped: true})
			continue
		}
		out = append(out, pageOwner{Name: clean(personWords(o))})
	}
	return out
}

// quoteText preserves reading structure while making other controls visible.
// The template still escapes this plain string for its HTML context.
func quoteText(s string) string {
	var b strings.Builder
	for _, r := range s {
		if isControl(r) && r != '\n' && r != '\t' {
			quoted := strconv.QuoteRuneToASCII(r)
			b.WriteString(quoted[1 : len(quoted)-1])
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// owns reports whether o is one of the card's owners, so "waits on" is
// shown only when it names someone else.
func owns(owners []Owner, o Owner) bool {
	for _, x := range owners {
		if x == o || (x.Kind == OwnerHuman && o.Kind == OwnerHuman) {
			return true
		}
	}
	return false
}

// refCell is the strip's designator: a short kind and the id.
func refCell(it Item) (string, string) {
	switch it.Ref.Kind {
	case RefBead:
		return "bead", it.Ref.ID
	case RefForge:
		label := refLabel(it)
		if kind, n, ok := strings.Cut(label, " "); ok {
			return kind, n
		}
		return "forge", it.Ref.ID
	case RefObligation:
		kind := "request"
		for _, e := range it.Evidence {
			if e.Field == "kind" && e.Value != "" {
				kind = e.Value
			}
		}
		return "amq", clean(strings.ReplaceAll(kind, "_", " "))
	case RefExternal:
		provider := strings.TrimPrefix(it.Source, "ext:")
		return clean(provider), clean(strings.TrimPrefix(it.Ref.ID, provider+":"))
	case "codex-goal":
		id := it.Ref.ID
		if len(id) > 8 {
			id = id[:8]
		}
		return "goal", id
	}
	return clean(it.Ref.Kind), clean(it.Ref.ID)
}

func buildSession(rs RosterSession, now time.Time) pageSession {
	ps := pageSession{Name: clean(sessionLabel(rs.Session))}
	for _, a := range rs.Agents {
		pa := pageAgent{Handle: clean(a.Handle), Liveness: a.Liveness, Human: a.Human, Invalid: !a.ValidHandle, Action: a.Action, Limited: a.LimitReached != nil && !a.LimitReached.Past}
		if a.Human {
			pa.Liveness = "human"
		}
		var counts []string
		switch {
		case a.CountError != "":
			counts = append(counts, "not counted: "+a.CountError)
		case !a.Counted:
			counts = append(counts, "unread not counted")
		default:
			eligible, passive, oldestEligible, _ := a.splitUnread()
			if eligible > 0 || passive > 0 {
				counts = append(counts, unreadLine(eligible, seconds(oldestEligible), passive))
			}
		}
		if a.DLQCount > 0 {
			counts = append(counts, strconv.Itoa(a.DLQCount)+" in DLQ")
		}
		if a.Obligations > 0 {
			counts = append(counts, "owes "+strconv.Itoa(a.Obligations))
		}
		pa.Counts = clean(strings.Join(counts, " · "))
		pa.Usage = clean(usageLine(a, now))
		pa.Context = clean(contextLine(a, now))
		for _, u := range a.Usage {
			if u.Unknown != "" {
				continue
			}
			pa.Split = append(pa.Split, windowName(u.Window)+": "+si(u.In)+" in, "+si(u.CacheRead)+" cache read, "+si(u.CacheWrite)+" cache write, "+si(u.Out)+" out")
		}
		ps.Agents = append(ps.Agents, pa)
	}
	for _, a := range rs.Quiet {
		ps.Quiet = append(ps.Quiet, clean(a.Handle))
	}
	uncounted := 0
	for _, a := range rs.Quiet {
		if !a.Counted && a.CountError == "" {
			uncounted++
		}
	}
	if uncounted > 0 {
		ps.Note = strconv.Itoa(uncounted) + " not in config.json: unread not counted"
	}
	return ps
}

// forgeHosts are the hosts of the configured forges. GitHub is the one
// forge the board reads, always at github.com.
var forgeHosts = map[string]bool{"github.com": true}

// httpsOnly keeps a link only when the URL parses as https on a forge host,
// with no credentials or port; anything else is shown as text, never as an
// anchor.
func httpsOnly(u string) string {
	p, err := url.Parse(u)
	if err != nil || hasControl(u) || p.Scheme != "https" || p.User != nil || p.Port() != "" || !forgeHosts[p.Host] {
		return ""
	}
	return u
}

// pluralize prints "n noun" or "n nouns".
func pluralize(n int, noun string) string {
	return strconv.Itoa(n) + " " + noun + plural(n)
}
