package board

import (
	"html/template"
	"io"
	"net/http"

	"github.com/avivsinai/agent-message-queue/internal/picture"
)

var ownerAuditReviewTemplate = template.Must(template.New("owner-audit-review").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Subject}}</title><style>{{.CSS}}</style></head><body>
<main class="review-sheet">
<nav class="review-nav" aria-label="Board"><a href="./#view-inbox">Back to Inbox</a></nav>
<article><h1>{{.Subject}}</h1><p class="review-meta">{{if .From}}From {{.From}} · {{end}}{{if .Kind}}{{.Kind}}{{end}}{{if .Created}} <time datetime="{{.CreatedAt}}">{{.Created}}</time>{{end}}</p>
<pre id="review-body" class="review-body">{{.Body}}</pre></article></main></body></html>`))

type ownerAuditReviewPage struct {
	Subject, From, Kind, Created, CreatedAt, Body string
	CSS                                           template.CSS
}

func writeOwnerAuditReviewPage(w io.Writer, message Message) error {
	subject := cleanTitle(message.Subject)
	if subject == "" {
		subject = "Review findings"
	}
	created := ""
	if at, ok := messageTime(message); ok {
		created = clockWords(at)
	}
	return ownerAuditReviewTemplate.Execute(w, ownerAuditReviewPage{
		Subject: subject, From: clean(message.From), Kind: kindWord(message.Kind, false),
		Created: created, CreatedAt: clean(message.Created), Body: picture.RedactBody(message.Body), CSS: template.CSS(pageCSS),
	})
}

func (l *Live) writeOwnerAuditReview(w http.ResponseWriter, r *http.Request) {
	values := r.URL.Query()
	event, session := values.Get("event"), values.Get("session")
	if len(values) != 2 || len(values["event"]) != 1 || len(values["session"]) != 1 || event == "" {
		http.NotFound(w, r)
		return
	}
	l.mu.Lock()
	var match Message
	found := false
	for _, item := range l.model.Inbox.Items {
		if item.Audit != nil && item.Audit.ReviewedEvent == event && item.Audit.Session == session && item.Audit.review != nil {
			if found {
				l.mu.Unlock()
				http.NotFound(w, r)
				return
			}
			match, found = *item.Audit.review, true
		}
	}
	l.mu.Unlock()
	if !found {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Security-Policy", pageCSP+"; frame-ancestors 'none'")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := writeOwnerAuditReviewPage(w, match); err != nil && l.Logf != nil {
		l.Logf("owner audit review render: %v", err)
	}
}
