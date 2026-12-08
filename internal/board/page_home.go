package board

import "strconv"

const (
	homeNeedsLimit   = 4
	homeDecidedLimit = 2
)

type homePage struct {
	Needs       []homeItem
	NeedsMore   string
	Decided     []homeItem
	DecidedMore string
	Flow        []homeStage
	Floor       []pageCount
}

type homeItem struct {
	Target   string
	Title    string
	Summary  string
	Kind     string
	From     string
	Age      string
	Blocking bool
}

type homeStage struct {
	Title string
	Count int
}

func init() {
	registerPage(PageDefinition{ID: "home", Title: "Home", Read: readHomePage})
}

func readHomePage(m Model) (any, error) {
	now := m.GeneratedAt
	inbox := buildInboxPage(m.Inbox, now)
	page := homePage{}
	for i, item := range inbox.Items {
		if i == homeNeedsLimit {
			break
		}
		page.Needs = append(page.Needs, homeItem{
			Target: item.ID, Title: item.Title, Summary: item.Summary,
			Kind: item.Kind, From: item.From, Age: item.Age, Blocking: item.Blocking,
		})
	}
	if more := inbox.Count - len(page.Needs); more > 0 {
		page.NeedsMore = strconv.Itoa(more) + " more in Inbox"
	}
	for i, item := range inbox.Decided {
		if i == homeDecidedLimit {
			break
		}
		page.Decided = append(page.Decided, homeItem{
			Target: item.ID, Title: item.Title, Summary: item.Chose,
			Kind: "Decided without you", From: item.From, Age: item.Age,
		})
	}
	if more := len(m.Inbox.Decided) - len(page.Decided); more > 0 {
		page.DecidedMore = strconv.Itoa(more) + " more in Inbox"
	}
	for _, stage := range m.Flow {
		page.Flow = append(page.Flow, homeStage{Title: stage.Title, Count: len(stage.CardIDs) + stage.Omitted})
	}
	if !m.Stale {
		page.Floor = buildFloorPage(m, now).Counts
	}
	return page, nil
}
