package format

import (
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"
)

// TriageKey is the header context key that carries facts which help the
// owner sort a question.
const TriageKey = "triage"

const (
	triageLookForMax   = 120
	triageLinkLabelMax = 40
	triageLinkURLMax   = 2048
	triageLinksMax     = 3
	triageContextPath  = "context." + TriageKey
)

// Triage helps the owner sort a question. Every field is optional.
type Triage struct {
	LookFor string `json:"look_for,omitempty"`
	Effort  string `json:"effort,omitempty"` // glance | minutes | deep
	Links   []Link `json:"links,omitempty"`
}

// Link is one address a question offers the owner.
type Link struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

var triageContractKeys = map[string]string{
	"look_for": "text",
	"effort":   "text",
	"links":    "list",
}

var triageLinkContractKeys = map[string]string{
	"label": "text",
	"url":   "text",
}

// ParseTriage reads context.triage. present is false when the block is
// absent. It refuses an unknown key, an effort outside the three words,
// more than 3 links, a label over 40 code points, and an address that is
// not https or loopback http.
func ParseTriage(context map[string]any) (t Triage, present bool, err error) {
	raw, ok := context[TriageKey]
	if !ok {
		return Triage{}, false, nil
	}
	object, ok := raw.(map[string]any)
	if !ok {
		return Triage{}, true, fmt.Errorf("%s: want an object", triageContextPath)
	}
	if err := checkContractObject(triageContextPath, triageContractKeys, object); err != nil {
		return Triage{}, true, err
	}

	if value, ok := object["look_for"]; ok {
		t.LookFor = value.(string)
		switch {
		case strings.TrimSpace(t.LookFor) == "":
			return Triage{}, true, fmt.Errorf("%s.look_for: want a non-empty string or an absent key", triageContextPath)
		case utf8.RuneCountInString(t.LookFor) > triageLookForMax:
			return Triage{}, true, fmt.Errorf("%s.look_for: longer than %d code points", triageContextPath, triageLookForMax)
		case strings.ContainsFunc(t.LookFor, IsControl):
			return Triage{}, true, fmt.Errorf("%s.look_for: want one line without control characters", triageContextPath)
		case strings.ContainsFunc(t.LookFor, IsBidiControl):
			return Triage{}, true, fmt.Errorf("%s.look_for: contains a bidi control character", triageContextPath)
		}
	}

	if value, ok := object["effort"]; ok {
		t.Effort = value.(string)
		switch t.Effort {
		case "glance", "minutes", "deep":
		default:
			return Triage{}, true, fmt.Errorf("%s.effort: want glance, minutes or deep, got %q", triageContextPath, t.Effort)
		}
	}

	value, ok := object["links"]
	if !ok {
		return t, true, nil
	}
	links := value.([]any)
	if len(links) > triageLinksMax {
		return Triage{}, true, fmt.Errorf("%s.links: more than %d entries", triageContextPath, triageLinksMax)
	}
	t.Links = make([]Link, 0, len(links))
	for i, rawLink := range links {
		path := fmt.Sprintf("%s.links[%d]", triageContextPath, i)
		object, ok := rawLink.(map[string]any)
		if !ok {
			return Triage{}, true, fmt.Errorf("%s: want an object", path)
		}
		if err := checkContractObject(path, triageLinkContractKeys, object); err != nil {
			return Triage{}, true, err
		}
		label, hasLabel := object["label"]
		address, hasURL := object["url"]
		if !hasLabel {
			return Triage{}, true, fmt.Errorf("%s.label: required", path)
		}
		if !hasURL {
			return Triage{}, true, fmt.Errorf("%s.url: required", path)
		}
		link := Link{Label: label.(string), URL: address.(string)}
		switch {
		case strings.TrimSpace(link.Label) == "":
			return Triage{}, true, fmt.Errorf("%s.label: empty", path)
		case strings.TrimSpace(link.Label) != link.Label:
			return Triage{}, true, fmt.Errorf("%s.label: starts or ends with white space", path)
		case utf8.RuneCountInString(link.Label) > triageLinkLabelMax:
			return Triage{}, true, fmt.Errorf("%s.label: longer than %d code points", path, triageLinkLabelMax)
		case strings.ContainsFunc(link.Label, IsControl):
			return Triage{}, true, fmt.Errorf("%s.label: contains a control character", path)
		case strings.ContainsFunc(link.Label, IsBidiControl):
			return Triage{}, true, fmt.Errorf("%s.label: contains a bidi control character", path)
		}
		if err := validateTriageLink(link.URL); err != nil {
			return Triage{}, true, fmt.Errorf("%s.url: %v", path, err)
		}
		t.Links = append(t.Links, link)
	}
	return t, true, nil
}

// Host is the host and port of a link that ParseTriage accepted. A reader
// shows it beside the label, so a label cannot pass for another site.
func (l Link) Host() string {
	u, err := url.Parse(l.URL)
	if err != nil {
		return ""
	}
	return u.Host
}

func validateTriageLink(raw string) error {
	if raw == "" {
		return fmt.Errorf("want a non-empty URL")
	}
	if len(raw) > triageLinkURLMax {
		return fmt.Errorf("longer than %d bytes", triageLinkURLMax)
	}
	if strings.ContainsFunc(raw, IsControl) {
		return fmt.Errorf("contains a control character")
	}
	if strings.ContainsFunc(raw, IsBidiControl) {
		return fmt.Errorf("contains a bidi control character")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid URL")
	}
	if u.User != nil {
		return fmt.Errorf("an address must not carry a user name or password")
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("want an absolute URL with a host")
	}
	for _, r := range host {
		if r > 127 {
			return fmt.Errorf("link host must be ASCII; use the xn-- form")
		}
	}
	switch {
	case strings.EqualFold(u.Scheme, "https"):
		return nil
	case strings.EqualFold(u.Scheme, "http"):
		if strings.EqualFold(host, "localhost") || host == "127.0.0.1" || host == "::1" {
			return nil
		}
		return fmt.Errorf("plain http is allowed only for loopback (localhost, 127.0.0.1 or [::1])")
	default:
		return fmt.Errorf("want https or loopback http, got scheme %q", u.Scheme)
	}
}
