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
	if s == nil || s.root == nil {
		return nil, fmt.Errorf("approval root is unavailable")
	}
	if s.scopeErr != nil {
		return nil, fmt.Errorf("approval root scope is invalid: %w", s.scopeErr)
	}
	if now.IsZero() {
		return nil, fmt.Errorf("invalid list time")
	}
	state, err := load(s.root)
	if err != nil {
		return nil, err
	}
	for _, request := range state.Requests {
		request.Status = request.StatusAt(now)
		if request.Status == Approved && !now.Before(request.ExpiresAt) {
			// Match the audited expiry view without releasing the stored active
			// attempt or writing an outcome during a read-only listing.
			request.Status = Expired
		}
		requests = append(requests, request)
	}
	sort.Slice(requests, func(i, j int) bool {
		if requests[i].RequestedAt.Equal(requests[j].RequestedAt) {
			return requests[i].ID < requests[j].ID
		}
		return requests[i].RequestedAt.Before(requests[j].RequestedAt)
	})
	return requests, nil
}
