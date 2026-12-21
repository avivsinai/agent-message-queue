package board

import (
	"fmt"
	"time"
)

// RetroScheduleData is the stored result and schedule metadata shown by Work.
// Loading it never computes a retro or sends mail.
type RetroScheduleData struct {
	LastSlot     *time.Time
	RanAt        time.Time
	Manual       bool
	Error        string
	Warning      string
	View         *RetroView
	AskRoutes    []RetroAskRouteSeat
	AskRouteNote string
}

type pageRetro struct {
	Zone, Schedule, LastRun, Next string
	Error                         string
	Warning                       string
	HasResult                     bool
	Requests, Open                int
	OwnerWait                     string
	Seats                         []pageRetroSeat
	AMQQuestions, DialogQuestions int
	AskRouteNote                  string
	CanRun                        bool
}

type pageRetroSeat struct {
	Session, Handle  string
	Requests, Open   int
	FirstReply, Done string
	FollowUps        int
}

func retroPageDuration(seconds float64) string {
	if seconds <= 0 {
		return "not measured"
	}
	d := time.Duration(seconds * float64(time.Second)).Round(time.Second)
	switch {
	case d < time.Minute:
		return "<1 min"
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h", int(d/time.Hour))
	default:
		return fmt.Sprintf("%d d", int(d/(24*time.Hour)))
	}
}

func retroPageMedianMedianMax(median, max float64, measured int) string {
	if measured == 0 {
		return "not measured"
	}
	return retroPageDuration(median) + " / " + retroPageDuration(max)
}

func buildRetroPage(m Model, now time.Time, zone *time.Location) pageRetro {
	zoneName := zone.String()
	if zoneName == "Local" {
		zoneName, _ = now.In(zone).Zone()
	}
	page := pageRetro{Zone: zoneName, Schedule: "every Sunday at 06:30 (" + zoneName + ")", LastRun: "No retro has run.", CanRun: m.RetroRunEnabled}
	if m.Retro == nil {
		return page
	}
	if !m.Retro.RanAt.IsZero() {
		page.LastRun = clockWordsIn(m.Retro.RanAt, zone)
	}
	page.Next = "due now"
	if m.Retro.LastSlot != nil {
		local := m.Retro.LastSlot.In(zone)
		year, month, day := local.Date()
		next := time.Date(year, month, day+7-int(local.Weekday()), 6, 30, 0, 0, zone)
		if next.After(now) {
			page.Next = clockWordsIn(next, zone)
		}
	}
	page.Error = m.Retro.Error
	page.Warning = m.Retro.Warning
	page.AskRouteNote = m.Retro.AskRouteNote
	if m.Retro.View == nil {
		return page
	}
	page.HasResult = true
	page.Requests = m.Retro.View.Requests
	if wait := m.Retro.View.OwnerWait; wait != nil && wait.Items > 0 {
		page.OwnerWait = retroPageDuration(wait.Seconds / float64(wait.Items))
	} else {
		page.OwnerWait = "not measured"
	}
	for _, seat := range m.Retro.View.Seats {
		page.Open += seat.Open
		page.Seats = append(page.Seats, pageRetroSeat{
			Session: seat.Session, Handle: seat.Handle, Requests: seat.Requests, Open: seat.Open,
			FirstReply: retroPageMedianMedianMax(seat.FirstReplyMedian, seat.FirstReplyMax, seat.Replied),
			Done:       retroPageMedianMedianMax(seat.DoneMedian, seat.DoneMax, seat.Closed), FollowUps: seat.FollowUps,
		})
	}
	for _, route := range m.Retro.AskRoutes {
		page.AMQQuestions += route.AMQQuestions
		page.DialogQuestions += route.DialogQuestions
	}
	return page
}
