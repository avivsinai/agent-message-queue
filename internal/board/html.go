package board

import (
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"html/template"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// Only the page template, the views and the style and script files are
// embedded, so nothing else under web/ (product and design records, review
// captures) is ever served.
var (
	//go:embed web/page.html
	pageHTML string
	//go:embed web/views/*.html
	viewTemplates embed.FS
	//go:embed web/*.css web/*.js
	webAssets embed.FS
)

// pageAssets lists the page's style and script files in load order: the
// shared base, then one web/<page>.css and web/<page>.js pair per page. A
// name may have only one of the two files. page.js runs as soon as it loads:
// it sets window.amqPage, selects the view and restores the saved state at
// once. Only the work that needs a later file (the Inbox routing and answer
// controls in inbox.js) waits for DOMContentLoaded. team.js and rules.js
// start themselves; team.js waits for DOMContentLoaded too.
var pageAssets = []string{"signoff", "page", "team", "team_org", "usage", "rules", "health", "inbox", "work"}

var (
	pageCSS = joinAssets(".css")
	pageJS  = joinAssets(".js")
)

// joinAssets joins the listed files of one kind in list order.
func joinAssets(ext string) string {
	var parts []string
	for _, name := range pageAssets {
		if data, err := webAssets.ReadFile("web/" + name + ext); err == nil {
			parts = append(parts, string(data))
		}
	}
	return strings.Join(parts, "\n")
}

var pageTemplate = sync.OnceValue(loadPageTemplate)

func loadPageTemplate() *template.Template {
	funcs := template.FuncMap{
		"clockText":   clockText,
		"senderWords": senderWords,
		"modelName":   plainModelName,
		"copyLabel":   copyLabel,
	}
	for name, fn := range teamPageFuncs {
		funcs[name] = fn
	}
	t := template.Must(template.New("page").Funcs(funcs).Parse(pageHTML))
	return template.Must(t.ParseFS(viewTemplates, "web/views/*.html"))
}

// pageCSP allows only the page's own stylesheet and script, by hash, so no
// markup that reached the page could run or restyle it.
var pageCSP = "default-src 'none'; script-src 'sha256-" + sha256Base64(pageJS) +
	"'; style-src 'sha256-" + sha256Base64(pageCSS) +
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
	p.AnswerNotice = answerNotice
	p.Live, p.CSP = true, liveCSP
	return writePage(w, m, p, viewsForConfig(m.Config), pageTemplate())
}

type pageData struct {
	WriteToken        string
	AnswerLimit       string
	AnswerNotice      string
	AnswerHoldMS      int64
	OwnerSendMaxBytes int
	Model             pageModel
	Stale             bool
	StaleText         string
	FreshnessWindow   int64
	CSS               template.CSS
	JS                template.JS
	CSP               string
	Title             string
	TabTitle          string
	Health            string
	PasskeyText       string
	Generated         string
	Confirmed         string
	Clock             string
	Sessions          string
	Fleet             string
	Sources           []pageSource
	Limits            []pageLimit
	Regenerate        string
	Version           string
	Live              bool
	DefaultView       string
	PrimaryNav        []viewLink
	Teams             []TeamSessionPage
	views             map[string]bool
	Inbox             pageInbox // only Count, for the page title
	healthStatus      *StatusView
}

// HasView reports whether this render contains a linked HTML section.
func (p pageData) HasView(id string) bool {
	return p.views[id]
}

// pageModel is the part of the model the page script reads: publication
// identity, the owner item count and the passkey state. Message bodies,
// evidence and the task catalogue stay in --json and model.json, so the page
// size does not grow with history.
type pageModel struct {
	Inbox       pageOwnerInbox `json:"inbox"`
	Passkey     *pagePasskey   `json:"passkey,omitempty"`
	Dir         string         `json:"dir"`
	GeneratedAt time.Time      `json:"generated_at"`
	PublishedAt time.Time      `json:"published_at,omitempty"`
	ConfirmedAt time.Time      `json:"confirmed_at,omitzero"`
	Generation  uint64         `json:"generation,omitempty"`
	Overlay     string         `json:"overlay_revision,omitempty"`
	Collector   string         `json:"collector,omitempty"`
}

// pagePasskey is the passkey state per address of the board: State for this
// computer, Proxy for the private address. A one-way card reads it, so that
// it names the setup before the owner chooses.
type pagePasskey struct {
	State string `json:"state"`
	Proxy string `json:"proxy,omitempty"`
}

type pageOwnerInbox struct {
	Count   int               `json:"count"`
	Notices []pageOwnerNotice `json:"notices,omitempty"`
}

type pageOwnerNotice struct {
	ID   string `json:"id"`
	Link string `json:"link"`
}

// passkeyText is the footer's passkey line in plain words, so the owner
// knows before a one-way answer that it cannot be confirmed here. A passkey
// that is ready shows no line, and so does a state the board does not know.
func passkeyText(m Model) string {
	if m.Passkey == nil {
		return ""
	}
	here, proxy := passkeyStateText(m.Passkey.State), passkeyStateText(m.Passkey.Proxy)
	switch {
	case m.Passkey.Proxy == "" || here == proxy:
		return here
	case here == "":
		return proxy + " on the private address"
	case proxy == "":
		return here + " on this computer"
	}
	return here + " on this computer. " + proxy + " on the private address"
}

func passkeyStateText(state string) string {
	switch state {
	case "unregistered":
		return "Passkey approval is off"
	case "unavailable":
		return "Passkey could not be read"
	}
	return ""
}

// staleText is the page's stale notice in plain words. The terminal faces
// print StalenessText; the page names the coordinator as its recovery actor.
func staleText(m Model) string {
	if !m.Stale {
		return ""
	}
	if m.PublishedAt.IsZero() {
		return "This board is out of date: its last update time is not known. It updates when the board service runs."
	}
	return "This board is out of date: it was last updated " + age(nowAge(m)) + " ago. Every number below is from then. It updates when the board service runs."
}

func confirmationTime(m Model) time.Time {
	if m.ConfirmedAt.IsZero() {
		return m.PublishedAt
	}
	return m.ConfirmedAt
}

func buildPageModel(m Model) pageModel {
	page := pageModel{Dir: projectLabel(m.Project, m.Dir), GeneratedAt: m.GeneratedAt, PublishedAt: m.PublishedAt, ConfirmedAt: m.ConfirmedAt, Generation: m.Generation, Overlay: m.OverlayRevision, Inbox: buildPageOwnerInbox(m.Inbox)}
	for _, source := range m.Sources {
		if source.Name == "board-collector" && source.Status == StatusDegraded {
			page.Collector = source.Detail
			break
		}
	}
	if m.Passkey != nil {
		page.Passkey = &pagePasskey{State: m.Passkey.State, Proxy: m.Passkey.Proxy}
	}
	return page
}

// buildPageOwnerInbox names the blocking items among the rendered cards (the
// first viewLimit); each notice links to its own card.
func buildPageOwnerInbox(inbox Inbox) pageOwnerInbox {
	out := pageOwnerInbox{Count: len(inbox.Items)}
	for _, item := range inbox.Items[:min(len(inbox.Items), viewLimit)] {
		if !item.Blocking {
			continue
		}
		anchor := inboxAnchor(item.ID)
		out.Notices = append(out.Notices, pageOwnerNotice{ID: anchor, Link: "#" + anchor})
	}
	return out
}

// sourceGap names what a source did not read. Its reason is never empty: a
// failed read gives its error, a partial read its coverage gap.
func sourceGap(s SourceView) string {
	var parts []string
	if s.Status == StatusDegraded || s.Status == StatusUnavailable {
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
	return clean(strings.Join(parts, "; "))
}

type pageSource struct {
	Name, Status, Age, Detail, Gap, Scope string
	Partial                               bool
}

type pageLimit struct {
	Account, Limits, Other string
	Reached                bool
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
	title := "AMQ Board"
	tabTitle := title
	if project := projectLabel(m.Project, m.Dir); project != "" {
		tabTitle += " - " + project
	}
	if configured := clean(m.Config.DisplayTitle); configured != "" {
		title, tabTitle = configured, configured
	}
	p := pageData{
		AnswerLimit:       answerTextLimit,
		AnswerHoldMS:      int64(m.Config.AnswerHold / time.Millisecond),
		OwnerSendMaxBytes: answerTextMaxBytes,
		Model:             buildPageModel(m),
		Stale:             m.Stale,
		// The one header prints the model's verdict or the same age verdict
		// the page timer derives.
		StaleText:       staleText(m),
		FreshnessWindow: int64(FreshnessWindow(m.Config) / time.Second),
		CSS:             template.CSS(pageCSS),
		JS:              template.JS(pageJS),
		CSP:             pageCSP,
		Title:           title,
		TabTitle:        tabTitle,
		Health:          HealthLine(m, now),
		PasskeyText:     passkeyText(m),
		Generated:       generated,
		Confirmed:       confirmed,
		Clock:           clock,
		Sessions:        pluralize(len(m.Sessions), "session"),
		Regenerate:      regenerate,
		Version:         clean(m.Version),
	}
	if hasControl(regenerate) {
		// A line with a control character would not paste as one command.
		p.Regenerate = ""
	}
	if m.Usage != nil && len(m.Usage.Fleet) > 0 {
		p.Fleet = clean(spendLine(m.Usage.Fleet, now))
		for _, a := range m.Usage.Accounts {
			other := ""
			if a.OtherSessions > 0 {
				other = "other sessions (" + otherCount(a) + "): " + spendLine(a.Other, now)
			}
			if a.Detail != "" {
				other = strings.TrimPrefix(other+" · "+a.Detail, " · ")
			}
			p.Limits = append(p.Limits, pageLimit{
				Account: accountName(a.Key), Limits: clean(limitsLine(a.Limits, now, a.Harness)),
				Other: clean(other), Reached: slices.ContainsFunc(a.Limits, func(l usage.Limit) bool {
					return reachedLimitInForce(l, now)
				}),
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
				ps.Detail = sourceGap(s)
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

	p.Inbox = pageInbox{Count: len(m.Inbox.Items)}
	return p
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
	if s == "" {
		return s
	}
	word, _, _ := strings.Cut(s, " ")
	for _, r := range word {
		if r < 'a' || r > 'z' {
			return s
		}
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// pluralize prints "n noun" or "n nouns".
func pluralize(n int, noun string) string {
	return strconv.Itoa(n) + " " + noun + plural(n)
}
