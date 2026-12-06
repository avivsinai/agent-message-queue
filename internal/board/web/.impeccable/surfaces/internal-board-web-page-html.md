---
version: 1
slug: "internal-board-web-page-html"
primary_target: "internal/board/web/page.html"
related_targets: ["internal/board/web/page.css","internal/board/web/page.js","internal/board/html.go","internal/board/html_views.go"]
---

# Board work navigator

Mode: Operate. Primary target: internal/board/web/page.html. Related targets: page.css, page.js, ../html.go, ../html_views.go.

## Direction contract

Start each primary view with the view name and one large fact. Inbox leads with the waiting count, Flow with the first populated stage and its count, Floor with the first recorded state count, and Cost with the fleet cost sentence. The ink-colored masthead and three-stroke queue mark identify the project at a glance.

On a wide screen, Inbox places decisions and mail side by side. Each Flow stage occupies a horizontal row with its cards in a grid. Floor places individual warnings above seat plates grouped by session. Cost uses aligned figures and grouped account readings.

On a phone, the masthead wraps, mail follows the decision list, stage names stay horizontal, plates stack and the Cost tables expose each cell’s label. Focus follows the visible controls. Statuses retain their written evidence in both themes.
