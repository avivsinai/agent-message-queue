---
name: AMQ Work Navigator
description: A readable work list with inline context and safe commands.
colors:
  page: "#f7f6f2"
  surface: "#fff"
  subtle: "#eeede7"
  ink: "#1b2531"
  muted: "#525c67"
  divider: "#d3d4ce"
  control: "#7c8797"
  accent: "#294bc9"
  selected: "#eaf0ff"
  warning: "#825400"
  warning-bg: "#fff4d6"
  error: "#b42318"
  page-dark: "#131922"
  surface-dark: "#1d2632"
  subtle-dark: "#26313e"
  ink-dark: "#f1f4f8"
  muted-dark: "#b2bdcb"
  divider-dark: "#394654"
  control-dark: "#7f8da1"
  accent-dark: "#a8c0ff"
  selected-dark: "#253451"
  warning-dark: "#ffd17d"
  warning-bg-dark: "#382d18"
  error-dark: "#ffb4ac"
typography:
  headline:
    fontFamily: "system-ui, -apple-system, BlinkMacSystemFont, \"Segoe UI\", sans-serif"
    fontSize: "clamp(2.25rem, 3.8vw, 3.75rem)"
    fontWeight: 680
    lineHeight: 1.08
    letterSpacing: "-.03em"
  headline-compact:
    fontFamily: "system-ui, -apple-system, BlinkMacSystemFont, \"Segoe UI\", sans-serif"
    fontSize: "1.5rem"
    fontWeight: 700
    lineHeight: 1.25
    letterSpacing: "-.03em"
  title:
    fontFamily: "system-ui, -apple-system, BlinkMacSystemFont, \"Segoe UI\", sans-serif"
    fontSize: "1.125rem"
    fontWeight: 600
    lineHeight: 1.4445
  body:
    fontFamily: "system-ui, -apple-system, BlinkMacSystemFont, \"Segoe UI\", sans-serif"
    fontSize: "1rem"
    fontWeight: 400
    lineHeight: 1.5
  metadata:
    fontFamily: "system-ui, -apple-system, BlinkMacSystemFont, \"Segoe UI\", sans-serif"
    fontSize: ".875rem"
    fontWeight: 400
    lineHeight: 1.4286
  control:
    fontFamily: "system-ui, -apple-system, BlinkMacSystemFont, \"Segoe UI\", sans-serif"
    fontSize: ".9375rem"
    fontWeight: 600
    lineHeight: 1.3334
  code:
    fontFamily: "ui-monospace, \"SF Mono\", Menlo, Consolas, monospace"
    fontSize: ".875rem"
    lineHeight: 1.5
rounded:
  control: ".5rem"
  list: ".75rem"
spacing:
  tight: ".25rem"
  small: ".5rem"
  related: ".75rem"
  base: "1rem"
  row-y: "1.25rem"
  section: "1.5rem"
  workspace: "2rem"
  view: "3rem"
components:
  button:
    backgroundColor: "{colors.surface}"
    textColor: "{colors.accent}"
    typography: "{typography.control}"
    rounded: "{rounded.control}"
    padding: ".625rem .875rem"
    height: "2.75rem"
  button-hover:
    backgroundColor: "{colors.selected}"
  button-active:
    backgroundColor: "{colors.subtle}"
  button-disabled:
    backgroundColor: "{colors.subtle}"
    textColor: "{colors.muted}"
  button-failed:
    textColor: "{colors.error}"
  search:
    backgroundColor: "{colors.surface}"
    textColor: "{colors.ink}"
    typography: "{typography.body}"
    rounded: "{rounded.control}"
    padding: ".625rem .75rem"
    height: "2.75rem"
  navigation:
    textColor: "{colors.muted}"
    rounded: "{rounded.control}"
    padding: ".6875rem .875rem"
    height: "2.75rem"
  navigation-selected:
    borderColor: "{colors.accent}"
    textColor: "{colors.accent}"
  work-list:
    backgroundColor: "{colors.surface}"
    textColor: "{colors.ink}"
    rounded: "{rounded.list}"
  disclosure-content:
    backgroundColor: "{colors.subtle}"
    textColor: "{colors.ink}"
    rounded: "{rounded.control}"
    padding: "1rem"
  coverage:
    backgroundColor: "{colors.warning-bg}"
    textColor: "{colors.warning}"
    rounded: "{rounded.control}"
    padding: ".875rem 1rem"
  command:
    backgroundColor: "{colors.surface}"
    textColor: "{colors.ink}"
    typography: "{typography.code}"
    rounded: "{rounded.control}"
    padding: ".75rem"
---
# Design System: AMQ Work Navigator

## Overview

**Creative North Star: "The Work Navigator"**

The page uses warm paper and white records in light mode, blue-black and graphite in dark mode. An ink-colored masthead holds the queue mark and project. Each primary view opens with its name and one prominent fact. Records share an edge across the header, navigation and content.

Inline disclosures reveal context in place. Source-quote line breaks and tabs are preserved where a quote survives; other control characters appear as escapes. Color supports written state: warnings explain missing coverage, and errors identify failed operations. Local font stacks and CSS carry the system without external assets.

**Key Characteristics:**
- One navigation tree on every view: a desktop sidebar at 960 px and above, and a compact bar with More on narrower screens.
- Readable titles, body text, and metadata at distinct sizes.
- Flat surfaces, fine dividers, and restrained cobalt selection.
- Native inline disclosures and visible keyboard focus.
- Five primary destinations, Inbox, Home, Flow, Teams, and Cost; Floor and other destinations sit under More.
- Cobalt is reserved for what needs you, links, and navigation; stage tones stay neutral.
- Stage marks that fill as work advances: an empty circle for Backlog, a quarter, half, and three quarters for Ready, In progress, and In review, a full disc for Shipped, and a square for Blocked.
- Seat plates group by session, with a written state, evidence and activity. State glyphs accompany their labels.
- An index inside the Teams page selects one team. Only declared team sessions appear; a declared team lead is not required. Closed teams with a managed resume stay in the index and are marked Closed. JavaScript hides unselected articles; without it, every article remains visible for its index link. Team places conversation on the left and Mission, the latest team-lead report and Agents on the right. The coordinator supplies routing, not an extra card. Every non-human role except lead and coordinator is coder-class; a missing role is Unknown. Repo comes from the shared team record, falling back to the declared project name or base-root basename. Closed teams are not listed unless their managed launch can be resumed. The existing launch preview places Close team on a vacant team and Resume team on a closed managed team. A live or unverified team can ask its declared lead to close safely. Adding a seat to an existing team is not a board action. Mission quotes the earliest direct coordinator-to-team-lead or owner-to-team-lead message, preferring its subject to the first 160 body characters; both a cut window and the sender are named. The shared record also supplies the optional creation date; a closed team omits open since. Each cut thread names its retained message count and participants. With live owner authority and exactly one declared lead, an always-open Message card below the conversation uses the existing send.handle action for that child session. It has a rounded composer and a normal To: lead pill inside the card, but no heading above it or message-kind selector. The lead classifies messages. Section labels stay small and muted. Waits for you uses a solid `--wait` chip with white text. Running keeps green and other Team state chips stay neutral. The creation date uses the reference `Jan 2, 2006` format. Static or seat-pinned boards do not show a composer. Owner questions matching a member's exact session and handle merge into the timeline by time. A latest discussion label and a waiting owner answer stay distinct. Waiting rows have a subtle warning edge and a plain Inbox link only when that view exists. Questions, messages and presence name their own source failures; absent tools and hook activity add no invented warning. Below 860 px the facts come first. Long messages retain an eight-line preview outside their disclosure. Native disclosures expand the bounded text without losing the chat reading position during view navigation. Unavailable launch facts and creation times are omitted rather than replaced with guesses.

## Colors

### Primary
Cobalt identifies actions, the selected destination underline and work awaiting the owner. A pale accent surface distinguishes the Inbox count and selected text.

### Secondary
Warning ink and its pale background (`warning`, `warning-bg`) identify incomplete coverage and old observations. Error ink (`error`) marks failed copy and refresh states. These states also use words.

### Neutral
White rows sit on warm paper. In dark mode, graphite rows sit on blue-black. Fine dividers separate records and the stronger control tone marks interactive boundaries.

**The Written State Rule.** State is stated in words; color reinforces the words.

## Typography

**Body Font:** system-ui with local platform fallbacks.
**Label/Mono Font:** ui-monospace with SF Mono, Menlo, and Consolas fallbacks.

The type is plain and readable. View headings lead; record titles support scanning; body text explains the reason; metadata supplies context. There is no display type role or condensed label face.

### Hierarchy
- The five primary view names use 1.375rem. The lead fact scales from 2.25rem to 3.75rem, with a 1.875rem to 3.125rem scale for the longer Cost sentence.
- Title: record titles and section headings.
- Body: reasons and descriptions, with a repeated maximum line length of 66ch.
- Metadata: ownership, age, source observations, and field labels.
- Control: buttons and disclosure labels; navigation has the same size and weight with a slightly taller line height.
- Code: command fields and references. Times, counts, and ages use tabular numerals. Conventional-commit prefixes use Code as a small chip. Scrollbars and native controls take the theme (scrollbar colors, accent color).

**The Reading Size Rule.** Compact layouts reflow rows and controls without reducing body or metadata type.

## Layout

The shell aligns the masthead contents, destinations and page content. Its maximum width is 96rem with 2.5rem side gutters on wide screens.

At 959px and below, gutters become 1rem, the bar stays one row down to 360px, and search fills its row. Snapshot age remains visible at compact widths. At 600px and below, work rows become one column; copy actions keep their natural width. Metadata wraps and definition lists stack. Work rows use 1.25rem by 1.5rem padding on wide screens and 1rem on small screens. Shared spacing steps are in the frontmatter.

Flow dedicates one row to each stage and lays cards in columns beside its stage name. Floor groups seat plates by session. Inbox places the mail summary beside decisions from 960px and below decisions on narrower screens.

Without script, all views remain readable in document order. With script, one destination is shown at a time. Print shows all views and removes navigation and controls.

## Elevation & Depth

Depth comes from tone and borders. Work and source lists have a 1px divider border. Rows share one list container and are separated by 1px rules. Disclosed context uses a subtle inset surface. No shadows are defined.

**The Flat Surface Rule.** Use surface tones and fine dividers for grouping; the system has no shadows.

## Shapes

Controls and inset context have gently rounded corners (`control`); list containers have a larger radius (`list`). Inputs and buttons use a 1px control border. Focus uses a 3px accent outline with a 3px offset. Controls have a minimum height of 2.75rem; compact coverage summaries retain their native disclosure shape.

## Components

### Buttons
Outlined surface buttons use accent text. Hover uses the selected tone, active uses the subtle tone, and disabled uses muted text. Copy success changes the label to Copied; failure uses error ink and opens the selectable command. There is no green success fill. Button and navigation color changes take 150ms ease-out only when reduced motion is not requested.

### Inputs / Fields
Search has a visible label, surface fill, control border, and full-size body type. Commands use a readonly, resizable monospace textarea with a minimum height of 4.5rem. Both retain visible focus.

### Navigation
Primary destinations are Inbox (the default), Home, Flow, Teams, and Cost in one navigation tree before the content in tab order. Desktop uses a sidebar at 960 px and above; narrower screens keep the compact bar. Decisions, Floor, Models, Requests, Standing orders, History, Sources, and Appearance sit under More, in that order. A removed view leaves nothing behind: its section, its navigation link, and every in-page link to it go with it, and a saved view id that no longer exists falls back to Inbox. Inbox carries its count after the word when it is above zero, in accent ink in every state, and its accessible name says the count in words ("Inbox, 2 waiting"). The current destination uses accent ink on the selected tone. Links have a minimum height of 2.75rem. More stays open in the desktop sidebar. On narrow screens it opens with Enter or Space and closes with Esc, which returns focus to its summary, or with a click outside. Disclosure labels do not draw duplicate chevrons. Long-message controls use a bordered Show all button.

### Cards / Containers
A shared list surface groups work records; each row holds a title, a one-sentence summary clamped to two lines when the record has one, the reason, metadata, copy action, and Details. A conventional-commit prefix (feat, fix, and the like) is a quiet monospace chip on the subtle tone before the title, and the rest of the title is sentence-cased. Secondary source and agent lists use the same surface and divider treatment. On Floor, the wake-and-presence disclosure lists sessions with a live wake or recent presence first; the other sessions fold into one closed disclosure after it, "N sessions without recent presence". Empty states remain inside the list surface; search-empty feedback sits outside it.

### Flow Board
Each lifecycle stage has a horizontal name, state mark and count. An empty stage uses one quiet line. Populated stages hold a responsive card grid. At phone widths the name sits above a single column of cards.

Flow leads with the first populated stage in lifecycle order and the other populated stage counts alongside it. The Needs you section follows as a compact attention line linking to the Inbox. It shows the Inbox item count and oldest age, or "Nothing waits on you." Coverage follows the section as the same compact coverage disclosure every view uses (see Inline Disclosure). The legend and the stage rules are one disclosure whose summary is the legend and "How stages are decided"; search sits inline beside it on the same row, and an open disclosure takes the full row.

A card is a native disclosure: with script, its body opens as a side sheet fixed to the right edge (34rem, full height, a 1px control rule on its left, no shadow), Esc or Close returns focus to the card, and opening one sheet closes the others. The sheet slides 1.5rem in 150ms only when reduced motion is not requested. Without script, the body opens in place under the card. The summary is the bead's first "In plain words:" line when the record carries one; the owner reads "you" for the native human label, the agent's handle for an assignee, and "no owner yet" for neither. A "One-way door" flag follows Needs you in the same metadata line: a drawn 1.5px door outline (0.75rem wide by 1rem tall, with a quarter-width notch) in ink beside the written words, never colour alone. A card whose record lacks the plain line, an owner or a door says which in its side sheet ("Missing from the bead: …"); that is a note, not a floor problem.

### Station Plate
The Floor opens with its first reported state count and the other counts alongside it. Distinct warning rows precede the seat groups. A session heading spans its plates. Each plate carries its state, seat name, reason, work, inbox and activity, with its details in a side sheet.

### Inline Disclosure
Details use the drawn chevron and keep source evidence and selectable commands in the reading flow. The detail body uses subtle fill and 1rem padding. Coverage is a compact warning disclosure above each view's content, as wide as its summary while closed: the summary is "Incomplete coverage:" and each source named with a plain status (read failed, unavailable, partly read). The body names each source again with its status (a partly read source adds its coverage gap in the source's words) and that source's owner step: a detected command in the standard command field with its Copy button, or words such as Install sqlite3. "Nothing for you to do." follows only when the board knows no step exists, then "Sources says why." Raw read errors stay in Sources.

### Header
A cobalt tile with three white queue strokes identifies both the tab and the masthead. The tab uses an embedded SVG. On desktop, the brand and project at the left; at the right the snapshot time with its age and one button. Idle, the button reads Refresh and no status shows. When a newer snapshot waits, the button reads Update and one short status sentence sits beside the time; a failed refresh puts its sentence there in error ink. At 959px and below the header is two lines: the button sits beside the brand and the time takes the second line. There the Update label carries a waiting update and its sentence is read only by assistive technology; a failed refresh puts its sentence on a line of its own. A failed check keeps a waiting update. A view heading takes focus after a view change; it shows the focus ring only for keyboard focus, drawn around the heading's words.

### Request Rows
Requests is a reading lane. The headline sentence, the count of Inbox items as a link to the Inbox view, sits above the groups at title size, with the reminder that it is not a count of unfinished work and the "Include older than 14 days" checkbox under it in metadata size. One inline disclosure, "How this is counted", holds the count for requests to agents (one sentence that calls it the agents' bookkeeping), the coverage notes, and the recent and older partition. Each scoped addressee is a section heading with its count, holding one shared list surface of request rows. A row is a strip: the subject as title, then one observation per recipient as a drawn mark and words (a ring for no direct reply, in ink and medium weight; a filled disc for direct reply; a dashed ring for not assessed, both muted), with later thread messages after it, then kind, sender and recipients, and send time. The copy action is Copy thread command. A request without a direct reply has the copy action and Details: the message ID, bound tasks with their recorded states, text mentions, the attach control, and the owner commands. A replied request is a compact row with no commands. Each addressee shows five rows, replied or not, with a Show-more count of the rest that names `--json`. The reply-by time reads as "reply by 16:01 (in 11 min)" in the viewer's local time; once past, "(overdue 20 min)" follows in warning ink. The checkbox reveals one "Older than 14 days" disclosure at the end of the view: the same list surface with compact rows (subject, kind, people, and time), the view's search, and the newest 200 with a count of the rest. No row prints a namespace path outside a command.

### Inbox
Inbox is a reading lane, the owner's queue. The view heading is followed by the leading sentence in display type: "2 items wait on you, 1 blocks work." or "Nothing waits on you." One shared list surface holds a row per item, blocking first, then oldest first: the first 25, with a count of the rest that points to `--json`; an item not shown links to the view. A row, top to bottom: the title, with the drawn diamond and the words Blocks work in accent when the item blocks work; one metadata line (kind or bead, sender, age, and reply by, in warning ink with "(overdue)" once the time has passed); the summary sentence; the options as a definition list, one entry per option divided by fine rules, the label in ink and weight 600 with "Recommended" under it in muted words, then the option's summary and its "For:" and "Against:" lists in metadata size; "Reasons:" below the recommended option names its stated reasons, and "If you answer later: …" names the fallback in muted metadata; the copy buttons, one per option labelled "Copy answer: <option>", the recommended first, then "Copy free answer"; and Details holding every command of the row as a command field, so a failed copy has a field to select. A plain question shows one "Copy answer"; a decision bead shows "Copy show bead"; a request without an answer command says why in muted words. A question whose context names door one-way carries the "One-way door" mark beside the title (the same drawn door as on Flow), and a one-way-door task folds its own row into the question that names it; an open bead with the native human label is itself an Inbox row with its show-bead command. There are no cards inside a row and no icons. After the list, "Mail for you" lists one compact row per session with its unread count, oldest age, and "Copy read command", under one muted sentence that mail is not counted as a decision. The empty state sits inside the list surface: "Nothing waits on you. Agents ask here when a decision is yours." The Flow attention line links to the Inbox view: the row's title takes focus when a record link targets it. One closed native disclosure, "Answered (last 12h)", follows the work-list and precedes decisions taken without the owner. Each row repeats the question, the chosen words and time, and the drained-receipt evidence: "read by <handle> at <time>" or "delivered, not read yet". A chat-settled question instead says "settled in chat", links the cited owner message, and shows no receipt because no answer was delivered. Another root or a missing receipt is never called read. These records share the work-list typography and Details, but count nowhere in Needs you, the Inbox headline, or mail.

### Cost
Cost is a reading lane of sentences and three real tables. Current allowances lead in one desktop row and stack on the phone. Each item pairs the remaining figure with its window, reset and account. Meters use neutral ink above 25 percent, warning ink and “Low” at 25 percent or less, and error ink and “Critical” at 10 percent or less. The billing-kind table aligns 5 h and 7 d values and puts qualifications below each row. Per-provider accounts follow. Older snapshots keep the list-price sentence. The price date and unpriced token counts use muted ink. "By seat", "Turns a mail alert started", and "By model" (over the longest window, 7 d) are `<table>` elements with a caption at title size, column header cells with scope, and a row header cell for the model or seat, on the list surface with fine row rules. Numbers are right-aligned tabular figures. The Share column is a number with a 4px bar under it: the subtle track and a fill in the neutral `control` tone, drawn as an inline SVG rectangle so no style attribute is needed. A share is a measurement, so it is never accent, and a row with no price says "not counted". A model id or a handle never breaks inside itself. The seat cell holds the handle and, under it, one muted metadata line with the session and harness; seat rows list by cost, and the account's other sessions follow last in muted ink, their line naming the session count and the account. Limits is one list surface with one entry per account, the account in ink and weight 600 and each limit sentence on its own line; a reached limit uses warning ink with its words. There is no chart, sparkline, or ring. A table wider than the lane scrolls inside its own container; at 600px and below each table row becomes a definition list, each cell under its column's name.

Account groups use the provider as a heading, with a separate row for each account and its recorded limit text. Where typed plan-window data is available, place a labeled meter beside the remaining percentage and reset time. Use muted ink for an inactive account and secondary spend. A missing reading takes a line of text without a meter.

### Models
Models is one comparison table for delivered-task outcomes. Its window,
coverage, unmatched-message rate, and generation time precede the table.
Each model row names the team and task size, then shows first pass, mean
rework rounds, takeover, escapes, false done, and cost per accepted task.
Every metric carries its delivered-task count. Zero is a measurement; a null
measurement is the word **unavailable**. Partial cost names its lower bound.

Top miss types open in an inline disclosure beneath their model. Examples
show task, short commit, verdict, severity, and brief coverage. Repository
paths become directory labels. At 600px and below, each model becomes a
labeled reading list and each value keeps its sample count beside it.

## Text view

The terminal opens with the owner’s Inbox, fleet Floor, a compact Flow, list-price cost and any gaps in work coverage. A named view gives the detail for one question.

## Do's and Don'ts

### Do:
- Do keep command text selectable and show a written copy result.
- Do use inline disclosure for evidence and secondary context.
- Do preserve readable type when the layout becomes one column.

### Don't:
- Don't use color alone to identify status.
- Don't spend cobalt on stage tones; it marks what needs you, links, and navigation.
- Don't use font glyphs for flag and observation marks; draw them in CSS with one 1.5px stroke so they match the stage marks and CI shapes. Floor station glyphs are the exception.
- Don't add flight-strip cells or condensed micro-labels. Cards appear on the owner-ratified Flow board, where each stage holds a sorted card grid, and on the Team chart, where each seat keeps its native link. Plates appear on the owner-ratified Floor and Team chart; other views stay as reading rows.
- Don't hide the keyboard focus outline.

## Team Chart

The chart uses one nested list on desktop, phone, print, and without script. With script, its summary counts unique session-and-handle seats, waiting questions, running seats, and unreadable teams. The legend uses only state words present in the model. Existing station tones style the cards. Neutral connectors use the control tone; waiting connectors use the wait tone and stay in the gaps between cards on the page background. Wait connectors have 4.72:1 contrast in the light theme and 3.55:1 in the dark theme. Written waits remain when color is unavailable. An unreadable team scopes the count to readable teams and says that its questions are not counted. An incomplete question read adds an explicit note and uses an at-least count rather than a bare zero.

Desktop Canvas positions the same list with CSSOM inside a fixed, clipped surface frame. A single lead card contains its team name. Consultants sit beside the lead, and coders sit below in one column. Prompt text comes only from existing station marker evidence: confirmed, unconfirmed, or exactly `prompt state not reported`; missing evidence never becomes `no prompt`. One non-interactive edge layer draws 2px neutral connectors and 3px dashed wait connectors on the surface. Drag pans, and arrow keys pan only when the frame itself has focus. Control or Command with the wheel and two-touch pinch zoom between 50 and 200 percent. Plus and minus zoom and zero fits on the focused frame; card key input stays native. Initial Fit stays at or above 75 percent, while explicit Fit may reach 50 percent. The focused or nearest card is the publication anchor; Fit clears it. Stable card ids let the existing page focus restoration work after replacement. Resize clamps without refitting. Only Canvas or List mode is stored. Phone and print reset the stage transform, and their CSS keeps the ordinary nested list.

Desktop Canvas adds JavaScript-only panel buttons inside each card and on an ambiguous team-name header. The separate Inbox or Floor target remains a native link. The panel moves the original server-rendered article or coordinator section into a side reading column; it never clones markup or reconstructs owner controls. Selection marks one Agents row and does not add a public coder fragment. The selected article comes from `selectTeam`, not panel visibility. Close, List, phone layout, and no-script rendering retain the ordinary article and chat reading position. Card text stays in sibling spans, never inside the panel buttons. List and phone hide those buttons, and the first fit measures the frame after the panel opens. Newly shown chats start at their newest message, and asynchronous fragment navigation preserves explicit panel focus. Escape inside a non-empty composer does not close; elsewhere it closes, retains the draft, and restores focus to the live card. An applied Update reselects the replacement article without resetting panel selection or the canvas view. The server renders the coordinator section visibly; Canvas hides it unless selected, while List, phone, print, and no-script rendering keep it available. Printing retains every team article.
