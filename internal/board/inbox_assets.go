package board

import _ "embed"

// Inbox keyboard assets are concatenated before the page computes its CSP hashes.
var (
	//go:embed web/inbox.css
	inboxCSS string
	//go:embed web/inbox_keys.js
	inboxJS string
)
