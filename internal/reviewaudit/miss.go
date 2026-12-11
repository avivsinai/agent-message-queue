package reviewaudit

var missNames = map[string]string{
	"X1": "Tests missing or weak",
	"X2": "Edge or error path missed",
	"X3": "A requirement in the brief ignored",
	"X4": "Changed what was not asked",
	"X5": "False claim",
	"X6": "Security or guard gap",
	"X7": "Quality-bar miss",
	"X8": "Documentation not updated",
}

// MissName uses the public task-tag meaning, not the internal miss code, on
// owner-facing cards. False rejects a miss from an unsupported future schema.
func MissName(code string) (string, bool) {
	name, ok := missNames[code]
	return name, ok
}
