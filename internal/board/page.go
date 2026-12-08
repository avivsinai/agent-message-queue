package board

import (
	"bytes"
	"embed"
	"fmt"
	"html/template"
	"path"
	"strings"
)

// PageReader projects the published model for one registered page. It reads
// no sources: a page changes only when the board's publication changes.
type PageReader func(Model) (any, error)

// PageDefinition is one server-rendered page. Its web/pages/<ID>.html partial
// is parsed as page-<ID> and receives the value returned by Read.
type PageDefinition struct {
	ID    string
	Title string
	Read  PageReader
}

var registeredPages []PageDefinition

// registerPage adds a page during package initialization. Registration order
// is navigation order; registeredPages is read-only after initialization.
func registerPage(p PageDefinition) {
	if !validPageID(p.ID) || p.Title == "" || p.Read == nil {
		panic("board: invalid page registration")
	}
	for _, existing := range registeredPages {
		if existing.ID == p.ID {
			panic("board: duplicate page " + p.ID)
		}
	}
	registeredPages = append(registeredPages, p)
}

func validPageID(id string) bool {
	if id == "" || id[0] < 'a' || id[0] > 'z' {
		return false
	}
	for _, r := range id {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

//go:embed web/pages/*.html
var pagePartials embed.FS

func parsePagePartials(t *template.Template) *template.Template {
	names, err := pagePartials.ReadDir("web/pages")
	if err != nil {
		panic(err)
	}
	for _, entry := range names {
		if entry.IsDir() || path.Ext(entry.Name()) != ".html" {
			continue
		}
		name := entry.Name()
		data, err := pagePartials.ReadFile("web/pages/" + name)
		if err != nil {
			panic(err)
		}
		id := strings.TrimSuffix(name, ".html")
		template.Must(t.New("page-" + id).Parse(string(data)))
	}
	return t
}

type registeredPageView struct {
	ID    string
	Title string
	Body  template.HTML
	Error string
}

func renderRegisteredPages(t *template.Template, m Model) ([]registeredPageView, error) {
	pages := make([]registeredPageView, 0, len(registeredPages))
	for _, definition := range registeredPages {
		page, err := renderRegisteredPage(t, definition, m)
		if err != nil {
			return nil, err
		}
		pages = append(pages, page)
	}
	return pages, nil
}

func renderRegisteredPage(t *template.Template, definition PageDefinition, m Model) (registeredPageView, error) {
	page := registeredPageView{ID: definition.ID, Title: definition.Title}
	data, err := definition.Read(m)
	if err != nil {
		page.Error = err.Error()
		return page, nil
	}
	var body bytes.Buffer
	if err := t.ExecuteTemplate(&body, "page-"+definition.ID, data); err != nil {
		return registeredPageView{}, fmt.Errorf("render board page %s: %w", definition.ID, err)
	}
	// html/template escaped the projection when it rendered this partial.
	page.Body = template.HTML(body.String())
	return page, nil
}
