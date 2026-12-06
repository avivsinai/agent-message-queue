package usage

// newestLimitObservations keeps values in their native read order. A later
// observation for the same owner/capability/bucket replaces the older one;
// it never overwrites the evidence of another owner.
func newestLimitObservations(history []LimitObservation) []LimitObservation {
	out := make([]LimitObservation, 0, len(history))
	at := map[string]int{}
	for _, observation := range history {
		limit := observation.Limit
		capability := limit.Name
		if limit.Kind == "reached" {
			capability = ""
		}
		key := observation.Provider + "\x00" + observation.RemoteKey + "\x00" + limit.Kind + "\x00" + capability + "\x00" + limit.Bucket
		i, exists := at[key]
		if !exists {
			at[key] = len(out)
			out = append(out, observation)
			continue
		}
		if !limit.AsOf.Before(out[i].Limit.AsOf) {
			out[i] = observation
		}
	}
	return out
}

func claudeLimitDiagnostic(remote string) LimitObservation {
	return LimitObservation{Provider: "anthropic", RemoteKey: remote,
		Limit: Limit{Kind: "unknown", Source: "none", Reason: claudeRelayOff}}
}
