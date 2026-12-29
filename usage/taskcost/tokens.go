package taskcost

import "github.com/avivsinai/agent-message-queue/usage/edge"

const (
	// TokenStatusOK means every accepted row carried valid token counts.
	TokenStatusOK = StatusOK
	// TokenStatusPartial marks a lower bound from rows without token counts,
	// non-exclusive lead work, or an open in-flight span.
	TokenStatusPartial = StatusPartial
	// TokenStatusUnavailable means no token counts can be attributed.
	TokenStatusUnavailable = StatusUnavailable

	// ReasonInFlight marks an open [start, now) working span whose counts and
	// cost are live lower bounds rather than settled task totals.
	ReasonInFlight = "in_flight"
)

// TokenUsage attributes normalized token counts to one task interval.
// Input is uncached input, CacheWrite1h is the one-hour subset of CacheWrite,
// Fresh is Input + Output + CacheWrite, and Total is Fresh + CacheRead.
type TokenUsage struct {
	Input        int64 `json:"input"`
	Output       int64 `json:"output"`
	CacheRead    int64 `json:"cache_read"`
	CacheWrite   int64 `json:"cache_write"`
	CacheWrite1h int64 `json:"cache_write_1h"`
	Fresh        int64 `json:"fresh"`
	Total        int64 `json:"total"`
}

// AddTokenUsage returns a with b's counts added field by field.
func AddTokenUsage(a, b TokenUsage) TokenUsage {
	return TokenUsage{
		Input:        a.Input + b.Input,
		Output:       a.Output + b.Output,
		CacheRead:    a.CacheRead + b.CacheRead,
		CacheWrite:   a.CacheWrite + b.CacheWrite,
		CacheWrite1h: a.CacheWrite1h + b.CacheWrite1h,
		Fresh:        a.Fresh + b.Fresh,
		Total:        a.Total + b.Total,
	}
}

// AddTokenUsagePtr combines two optional TokenUsage totals without inventing
// zeros when both are nil.
func AddTokenUsagePtr(a, b *TokenUsage) *TokenUsage {
	switch {
	case a == nil && b == nil:
		return nil
	case a == nil:
		v := *b
		return &v
	case b == nil:
		v := *a
		return &v
	default:
		v := AddTokenUsage(*a, *b)
		return &v
	}
}

// TokenCoverageStatus reports token coverage from its own numerator and
// denominator, independent of USD pricing.
func TokenCoverageStatus(tokenRows, acceptedRows int) string {
	switch {
	case tokenRows <= 0 || acceptedRows <= 0:
		return TokenStatusUnavailable
	case tokenRows >= acceptedRows:
		return TokenStatusOK
	default:
		return TokenStatusPartial
	}
}

func rowHasTokenCounts(counts edge.HistoryCounts) bool {
	if counts.In < 0 || counts.Out < 0 || counts.CacheRead < 0 || counts.CacheWrite < 0 ||
		counts.CacheWrite1h < 0 || counts.CacheWrite1h > counts.CacheWrite {
		return false
	}
	return counts.In > 0 || counts.Out > 0 || counts.CacheRead > 0 || counts.CacheWrite > 0 || counts.CacheWrite1h > 0
}

func addRowTokenCounts(dst *TokenUsage, counts edge.HistoryCounts) {
	dst.Input += counts.In
	dst.Output += counts.Out
	dst.CacheRead += counts.CacheRead
	dst.CacheWrite += counts.CacheWrite
	dst.CacheWrite1h += counts.CacheWrite1h
	fresh := counts.In + counts.Out + counts.CacheWrite
	dst.Fresh += fresh
	dst.Total += fresh + counts.CacheRead
}

func normalizedTokenStatus(r TaskCostResult) string {
	if r.TokenStatus != "" {
		return r.TokenStatus
	}
	if r.Tokens == nil {
		return TokenStatusUnavailable
	}
	if r.TokenRows > 0 && r.AcceptedRows > 0 {
		return TokenCoverageStatus(r.TokenRows, r.AcceptedRows)
	}
	return TokenStatusOK
}
