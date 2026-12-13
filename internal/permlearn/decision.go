package permlearn

// Kind is an owner-selected response to one permission pattern.
type Kind string

const (
	KindAllow Kind = "allow"
	KindTool  Kind = "tool"
	KindTeach Kind = "teach"
	KindBlock Kind = "block"
)

// Offered uses an allow-list of classes reviewed as safe for all four owner
// choices. Unknown, empty, and every hard class retain only "keep blocked".
func Offered(class RiskClass) []Kind {
	switch class {
	case RiskOther, RiskStop, RiskRemoteGit, RiskWrite:
		return []Kind{KindAllow, KindTool, KindTeach, KindBlock}
	default:
		return []Kind{KindBlock}
	}
}
