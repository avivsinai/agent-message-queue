package board

// OpenReviews returns the number of open review_request obligations at this
// station. Ordinary work does not consume reviewer capacity.
func (m Model) OpenReviews(station Station) int {
	count := 0
	for _, work := range openWorkForSeat(m, station) {
		if work.Kind == "review_request" {
			count++
		}
	}
	return count
}
