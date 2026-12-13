package board

import _ "embed"

// Team assets are concatenated before the page computes its CSP hashes.
var (
	//go:embed web/team.css
	teamCSS string
	//go:embed web/team_org.css
	teamOrgCSS string
	//go:embed web/team.js
	teamJS string
	//go:embed web/team_org.js
	teamOrgJS string
)
