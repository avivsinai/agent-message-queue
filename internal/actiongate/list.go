package actiongate

import (
	"fmt"
	"sort"
	"time"
)

// List returns the requests in one already-authorized root, ordered by
// request time and ID. It performs no expiry or retention writes. The caller
// decides which native sessions belong to its displayed project using the
// already-authenticated binding records; raw tool input cannot be recovered.
func (s *Store) List(now time.Time) ([]Request, error) {
	var requests []Request
	if now.IsZero() {
		return nil, fmt.Errorf("invalid list time")
	}
	err := s.transaction(now, func(state *State) error {
		for _, request := range state.Requests {
			request.Status = request.StatusAt(now)
			requests = append(requests, request)
		}
		return errReadOnly
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(requests, func(i, j int) bool {
		if requests[i].RequestedAt.Equal(requests[j].RequestedAt) {
			return requests[i].ID < requests[j].ID
		}
		return requests[i].RequestedAt.Before(requests[j].RequestedAt)
	})
	return requests, nil
}
