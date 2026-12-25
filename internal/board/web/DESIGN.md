---
name: AMQ Work Navigator
description: A readable work list with inline context and safe commands.
colors:
  page: "#FAF9F5"
  sidebar: "#F3F1EA"
  surface: "#FFFFFF"
  subtle: "#FAF9F5"
  active: "#E6E2D6"
  ink: "#1F1E1D"
  body: "#4A4843"
  muted: "#66645E"
  disabled: "#9C998F"
  placeholder: "#7A7870"
  divider: "#E5E1D6"
  row-line: "#EAE6DB"
  control: "#E5E1D6"
  accent: "#C6613F"
  accent-text: "#9A4A2A"
  accent-hover: "#6E3219"
  selected: "#E6E2D6"
  tint: "#EFECE3"
  warning: "#8A3A1C"
  warning-bg: "#FBEAE2"
  error: "#9A2F1C"
  error-bg: "#F6DCD6"
  good: "#2E6B45"
  good-bg: "#DCEFE2"
typography:
  headline:
    fontFamily: "Newsreader, Georgia, serif"
    fontSize: "32px"
    fontWeight: 500
    lineHeight: normal
    letterSpacing: "0"
  headline-compact:
    fontFamily: "Newsreader, Georgia, serif"
    fontSize: "24px"
    fontWeight: 500
    lineHeight: 1.25
    letterSpacing: "0"
  title:
    fontFamily: "Inter, system-ui, sans-serif"
    fontSize: "15px"
    fontWeight: 500
    lineHeight: 1.5
  body:
    fontFamily: "Inter, system-ui, sans-serif"
    fontSize: "15px"
    fontWeight: 400
    lineHeight: 1.5
  metadata:
    fontFamily: "Inter, system-ui, sans-serif"
    fontSize: "13px"
    fontWeight: 400
    lineHeight: 1.5
  control:
    fontFamily: "Inter, system-ui, sans-serif"
    fontSize: "15px"
    fontWeight: 400
    lineHeight: 1.5
  code:
    fontFamily: "ui-monospace, \"SF Mono\", Menlo, Consolas, monospace"
    fontSize: ".875rem"
    lineHeight: 1.5
rounded:
  control: "#E5E1D6"
  list: "14px"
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
    textColor: "{colors.ink}"
    typography: "{typography.control}"
    rounded: "{rounded.control}"
    padding: "5px 13px"
    height: "36px"
  button-hover:
    borderColor: "{colors.ink}"
  button-active:
    backgroundColor: "{colors.active}"
  button-disabled:
    backgroundColor: "{colors.surface}"
    textColor: "{colors.disabled}"
  button-failed:
    textColor: "{colors.error}"
  search:
    backgroundColor: "{colors.surface}"
    textColor: "{colors.ink}"
    typography: "{typography.body}"
    rounded: "{rounded.control}"
    padding: "10px 14px"
    height: "44px"
  navigation:
    textColor: "{colors.ink}"
    rounded: "{rounded.control}"
    padding: "6px 10px"
    height: "36px"
  navigation-selected:
    backgroundColor: "{colors.active}"
    textColor: "{colors.ink}"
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

The page uses a warm off-white ground and white records in one light theme. A pale sidebar holds the board name and grouped destinations; the queue mark stays the page icon. Each primary view opens with its name and one prominent fact. Records share an edge across the header, navigation and content.

Inline disclosures reveal context in place. Source-quote line breaks and tabs are preserved where a quote survives; other control characters appear as escapes. Color supports written state: warnings explain missing coverage, and errors identify failed operations. Local font stacks and CSS carry the system without external assets.

**Key Characteristics:**
- One grouped navigation tree on every view and at every width: a sticky sidebar above 860px, and the same sidebar as a static block above the page at 860px and below, its links folded under a Menu button when the script runs.
- Readable titles, body text, and metadata at distinct sizes.
- Flat surfaces, fine dividers, and restrained terracotta accents.
- Native inline disclosures and visible keyboard focus.
- HTML routes: Inbox, Teams, Rules, Health, and Usage.
- Health is ordered Problems, Sources, This computer. Rules separates standing
  rules, owner instructions, and applied Tool permissions. Usage retains its
  measurements without inferred totals.
- Terracotta is reserved for actions, links, and navigation; rust marks blocking work and seats that need a look.
- Stage marks that fill as work advances: an empty circle for Backlog, a quarter, half, and three quarters for Ready, In progress, and In review, a full disc for Shipped, and a square for Blocked.
- Seat plates group by session, with a written state, evidence and activity. State glyphs accompany their labels.
- An index inside the Teams page selects one team. Only declared team sessions appear; a declared team lead is not required. Closed teams with a managed resume stay in the index and are marked Closed. JavaScript hides unselected articles; without it, every article remains visible for its index link. Team places conversation on the left and Mission, the latest team-lead report and Agents on the right. The coordinator supplies routing, not an extra card. Every non-human role except lead and coordinator is coder-class; a missing role is Unknown. Repo comes from the shared team record, falling back to the declared project name or base-root basename. Closed teams are not listed unless their managed launch can be resumed. The existing launch preview places Close team on a vacant team and Resume team on a closed managed team. A live or unverified team can ask its declared lead to close safely. Adding a seat to an existing team is not a board action. Mission quotes the earliest direct coordinator-to-team-lead or owner-to-team-lead message, preferring its subject to the first 160 body characters; both a cut window and the sender are named. The shared record also supplies the optional creation date; a closed team omits open since. Each cut thread names its retained message count and participants. With live owner authority and exactly one declared lead, an always-open Message card below the conversation uses the existing send.handle action for that child session. It has a rounded composer and a normal To: lead pill inside the card, but no heading above it or message-kind selector. The lead classifies messages. Section labels stay small and muted. Waits for you uses rust ink on a pale rust wash. Running keeps green and other Team state chips stay neutral. The creation date uses the reference `Jan 2, 2006` format. Static or seat-pinned boards do not show a composer. Owner questions matching a member's exact session and handle merge into the timeline by time. A latest discussion label and a waiting owner answer stay distinct. Waiting rows have a subtle warning edge and a plain Inbox link only when that view exists. Questions, messages and presence name their own source failures; absent tools and hook activity add no invented warning. Below 860 px the facts come first. Long messages retain an eight-line preview outside their disclosure. Native disclosures expand the bounded text without losing the chat reading position during view navigation. Unavailable launch facts and creation times are omitted rather than replaced with guesses.

## Colors

### Primary
Terracotta (`accent`, `accent-text`, `accent-hover`) identifies actions and links. The active tone marks selected destinations. Rust identifies work awaiting the owner and seats that need a look. Primary buttons use ink with ground text.

### Secondary
Warning ink and its pale background (`warning`, `warning-bg`) identify incomplete coverage and old observations. Error ink (`error`) marks failed copy and refresh states. Green (`good`) marks successful and working states. These states also use words.

### Neutral
White rows sit on the warm ground. Fine outer dividers and lighter row rules separate records. The sidebar and selected navigation use their own quiet neutral tones.

**The Written State Rule.** State is stated in words; color reinforces the words.

## Typography

**Body Font:** Inter with system-ui and the local sans-serif fallback.
**Display Font:** Newsreader with Georgia and the local serif fallback.
**Label/Mono Font:** ui-monospace with SF Mono, Menlo, and Consolas fallbacks.

The type is plain and readable. View headings and card titles use the display face; body text explains the reason; metadata supplies context. Fonts are local stacks, with no network font download.

### Hierarchy
- The seven route names use 32px at every width. Card titles and the lead fact use 24px with 1.25 line height at every width.
- Title: 15px record titles and section headings support scanning.
- Body: 15px reasons and descriptions, with a repeated maximum line length of 66ch.
- Metadata: 13px ownership, age, source observations, and field labels.
- Control: buttons and disclosure labels use 15px; navigation uses 14px and badges use 12–13px.
- Code: command fields and references. Times, counts, and ages use tabular numerals. Conventional-commit prefixes use Code as a small chip. Scrollbars and native controls take the theme (scrollbar colors, accent color).

**The Reading Size Rule.** Compact layouts reflow rows and controls without reducing body or metadata type.

## Layout

The shell aligns the sidebar, live status, and page content. The main element supplies the outer gutter: 40px above the page and clamp(16px, 4vw, 48px) at the sides at every width. Each direct page or view is centered with automatic left and right margins and has its own 900px content-box limit; Teams uses the 1180px wide variant. Padding does not reduce those content widths.

At 860px and below, the sidebar stops being sticky and sits above the page as a static block with a bottom rule instead of a right rule. The page list lays its links in two columns, and in one column at 520px. The live status stays in the sidebar footer. With the script, a Menu button in the brand row folds the page and team links, so the page starts near the top. The button carries the Inbox count and `aria-expanded`; a link tap or Escape folds the links again, and the footer with a failed-update line stays outside the fold. Without the script the links stay open. There is no drawer or scrim at any width. At 600px and below, work rows become one column; copy actions keep their natural width. Metadata wraps and definition lists stack. Work rows use 18px by 20px padding on wide screens and 1rem on small screens. Shared spacing steps are in the frontmatter.

Flow dedicates one row to each stage and lays cards in columns beside its stage name. Floor groups seat plates by session. Inbox groups Waiting, Answered, and Between agents under its own tabs.

Without script, all views remain readable in document order. With script, one destination is shown at a time. Print shows all views and removes navigation and controls.

## Elevation & Depth

Depth comes from tone and borders. Work and source lists have a 1px divider border. Rows share one list container and are separated by 1px rules. Disclosed context uses a subtle inset surface. No shadows are defined.

**The Flat Surface Rule.** Use surface tones and fine dividers for grouping; the system has no shadows.

## Shapes

Controls and inset context have 10px corners; cards and list containers have a 14px radius. Inputs and buttons use a 1px line border. Focus uses a 3px accent outline with a 3px offset. Buttons have one size with a 36px minimum height and 5px by 13px padding; chips and tabs have a 34px minimum height, and search and form fields have a 44px minimum height. Coarse pointers retain 44px control targets. Compact coverage summaries retain their native disclosure shape.

## Components

### Buttons
Outlined surface buttons use ink text. Primary buttons use an ink fill with ground text. Hover uses the ink border, selected choices use the active tone, and a disabled control keeps its colors at 55% opacity. Copy success changes the label to Copied; failure uses error ink and opens the selectable command. There is no green success fill. Buttons, chips, tabs, and navigation ease their background and border over 140ms only when reduced motion is not requested. Chips and tabs are 13px pills; their counts read as part of the label, and the selected one takes the ink fill with ground text. Form buttons keep their natural width.

### Inputs / Fields
Search has a visible label, surface fill, control border, and full-size body type. Commands use a readonly, resizable monospace textarea at 14px (16px on coarse pointers) with a minimum height of 4.5rem. `field-sizing: content` grows command fields with their text up to 16rem, then scrolls; `rows` remains the fallback. Both retain visible focus.

### Navigation
The navigation is one flat list without group labels: Inbox, Teams, Rules, Usage, and Health. A Teams label then lists one row per open team, and each row opens that team's page. Inbox is the default. A view excluded by `pages` has no section, navigation link, or in-page link, and a route outside the active registry falls back to the landing view. Inbox and Teams carry real counts in their labels and accessible names, and Health carries a dot when a source needs a look. The brand row sets AMQ board in the display face at 600 and 21px, with the project name small and muted at its right. Links use 14px text with 16px icons; a count is 12px accent text at the right edge. Hover and the current destination use the active fill; hover turns the text to accent-hover and the current link is weight 600. The Teams label is a 12px muted word. Links have a 36px minimum height. Every width uses the same sidebar. The sidebar footer has one quiet live indicator, a failure reason, and Try again. There is no More menu, Appearance control, Refresh control, or session picker.

Inbox has three fragment routes for Waiting, Answered, and Between agents. The server renders all three panels. Script selects one, marks its link current, and applies optional Waiting type filters only to current rows. Between agents separates open, replied, and not-assessed requests without adding them to owner counts. Existing answer, dialog, overrule, and signoff controls stay in their original server-rendered cards.

### Cards / Containers
A shared list surface groups work records; each row holds a title, a one-sentence summary clamped to two lines when the record has one, the reason, metadata, copy action, and Details. A conventional-commit prefix (feat, fix, and the like) is a quiet monospace chip on the subtle tone before the title, and the rest of the title is sentence-cased. Secondary source and agent lists use the same surface and divider treatment. Teams keeps seat usage in one disclosure, with live or recent sessions before quiet sessions. An empty state is left-aligned: a 15px ink line and a muted sentence, padded like a row inside the list surface; search-empty feedback sits outside it. Health Sources stays a table at every width: a muted 13px header row, fine row rules, and the source name as the row heading. The Retro seat table sits on the list surface with the same header and rules; at 600px and below each of its rows stacks with its column names. The Retro figures are three display-serif numbers on one surface. A Rules explainer puts the definition beside a display-serif example, divided by a fine rule, and stacks them at 600px and below. Usage window choices are chips.

### Flow Board
Each lifecycle stage has a horizontal name, state mark and count. An empty stage uses one quiet line. Populated stages hold a responsive card grid. At phone widths the name sits above a single column of cards.

Flow leads with the first populated stage in lifecycle order and the other populated stage counts alongside it. The Needs you section follows as a compact attention line linking to the Inbox. It shows the Inbox item count and oldest age, or "Nothing waits on you." Coverage follows the section as the same compact coverage disclosure every view uses (see Inline Disclosure). The legend and the stage rules are one disclosure whose summary is the legend and "How stages are decided"; search sits inline beside it on the same row, and an open disclosure takes the full row.

A card is a native disclosure: with script, its body opens as a side sheet fixed to the right edge (34rem, full height, a 1px control rule on its left, no shadow), Esc or Close returns focus to the card, and opening one sheet closes the others. The sheet slides 1.5rem in 150ms only when reduced motion is not requested. Without script, the body opens in place under the card. The summary is the bead's first "In plain words:" line when the record carries one; the owner reads "you" for the native human label, the agent's handle for an assignee, and "no owner yet" for neither. A "One-way door" flag follows Needs you in the same metadata line: a drawn 1.5px door outline (0.75rem wide by 1rem tall, with a quarter-width notch) in ink beside the written words, never colour alone. A card whose record lacks the plain line, an owner or a door says which in its side sheet ("Missing from the bead: …"); that is a note, not a floor problem.

### Inline Disclosure
Details use the drawn chevron and keep source evidence and selectable commands in the reading flow. The detail body uses subtle fill and 1rem padding. Coverage is a compact warning disclosure above each view's content, as wide as its summary while closed: the summary is "Incomplete coverage:" and each source named with a plain status (read failed, unavailable, partly read). The body names each source again with its status (a partly read source adds its coverage gap in the source's words) and that source's owner step: a detected command in the standard command field with its Copy button, or words such as Install sqlite3. "Nothing for you to do." follows only when the board knows no step exists, then "Health says why." Raw read errors stay in Health.

### Header
Above 860px, one quiet live indicator and a screen-reader-only publication time sit at the top right without a bar, border, or background. At 860px and below they take their own right-aligned row above the page. A failed poll shows one reason line and Try again. There is no Refresh or Update button. A view heading takes focus after a view change; it shows the focus ring only for keyboard focus.

### Request Rows
Requests is a reading lane. The headline sentence, the count of Inbox items as a link to the Inbox view, sits above the groups at title size, with the reminder that it is not a count of unfinished work and the "Include older than 14 days" checkbox under it in metadata size. One inline disclosure, "How this is counted", holds the count for requests to agents (one sentence that calls it the agents' bookkeeping), the coverage notes, and the recent and older partition. Each scoped addressee is a section heading with its count, holding one shared list surface of request rows. A row is a strip: the subject as title, then one observation per recipient as a drawn mark and words (a ring for no direct reply, in ink and medium weight; a filled disc for direct reply; a dashed ring for not assessed, both muted), with later thread messages after it, then kind, sender and recipients, and send time. The copy action is Copy thread command. A request without a direct reply has the copy action and Details: the message ID, bound tasks with their recorded states, text mentions, the attach control, and the owner commands. A replied request is a compact row with no commands. Each addressee shows five rows, replied or not, with a Show-more count of the rest that names `--json`. The reply-by time reads as "reply by 16:01 (in 11 min)" in the viewer's local time; once past, "(overdue 20 min)" follows in warning ink. The checkbox reveals one "Older than 14 days" disclosure at the end of the view: the same list surface with compact rows (subject, kind, people, and time), the view's search, and the newest 200 with a count of the rest. No row prints a namespace path outside a command.

### Inbox
Inbox is a reading lane, the owner's queue. The view heading is followed by the leading sentence in display type: "2 items wait on you, 1 blocks work." or "Nothing waits on you." One shared list surface holds a row per item, blocking first, then oldest first: the first 25, with a count of the rest that points to `--json`; an item not shown links to the view. A card, top to bottom: one label line (kind or bead in accent ink and weight 600, then sender, age, and reply by, in warning ink with "(overdue)" once the time has passed); the title in display type, with the drawn diamond and the words Blocks work in accent when the item blocks work; the full question text in body ink; the options in the question's order, one bordered 12px-rounded box per option: "<letter> · <label>" in weight 600 (the same A, B, C the text view prints) with "Recommended" beside it in good ink, then the option's summary in body ink, then For and Against side by side in metadata size, stacked at 520px and below, an empty side omitted. On a page that can answer, the box is the answer button and uses the answer path of the old Choose button: hover draws the ink border, and the chosen box keeps the ink border on a #F7F5EF fill while its answer is held, sent, or unconfirmed; a sent answer leaves the boxes visible and disabled. On a read-only page the box is text. "Why recommended: …" follows the boxes and "If you answer later: …" names the fallback in muted metadata; then the Answer and Acknowledge buttons; then a closed Terminal commands disclosure with the copy buttons, one per option labelled "Copy answer: <option>", the recommended first, then "Copy free answer", and every command of the row as a command field, so a failed copy has a field to select. Terminal commands opens by default only on a card with no in-page action and no option boxes, so no command shows on a card by default. A plain question shows one "Copy answer"; a decision bead shows "Copy show bead"; a request without an answer command says why in muted words. A question whose context names door one-way carries the "One-way door" mark beside the title (the same drawn door as on Flow), and a one-way-door task folds its own row into the question that names it; an open bead with the native human label is itself an Inbox row with its show-bead command. Option boxes are the only bordered boxes inside a row; there are no icons. After the items, each plain message in the owner's unread mail is a read-only card with a "Message" kicker, its sender, subject and text, and no control. The empty state sits inside the list surface: "Nothing waits on you. Agents ask here when a decision is yours." The Flow attention line links to the Inbox view: the row's title takes focus when a record link targets it. One closed native disclosure, "Answered (last 12h)", follows the work-list and precedes decisions taken without the owner. Each row repeats the question, the chosen words and time, and the drained-receipt evidence: "read by <handle> at <time>" or "delivered, not read yet". A chat-settled question instead says "settled in chat", links the cited owner message, and shows no receipt because no answer was delivered. Another root or a missing receipt is never called read. These records share the work-list typography and Details, but count nowhere in Needs you, the Inbox headline, or mail.

Away until uses a quiet outlined disclosure with a visible chevron.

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
- Don't spend the accent on stage tones; it marks actions, links, and navigation.
- Don't use font glyphs for flag and observation marks; draw them in CSS with one 1.5px stroke so they match the stage marks and CI shapes. Floor station glyphs are the exception.
- Don't add flight-strip cells or condensed micro-labels. Cards appear on the owner-ratified Flow board, where each stage holds a sorted card grid, and on the Team chart, where each seat keeps its native link. Plates appear on the owner-ratified Floor and Team chart; other views stay as reading rows.
- Don't hide the keyboard focus outline.

## Team Chart

The chart uses one nested list on desktop, phone, print, and without script. With script, its summary counts unique session-and-handle seats, seats that wait for an open question or review request, running seats, and unreadable teams. The legend uses only state words present in the model. Existing station tones style the cards. Neutral connectors use the control tone; waiting connectors use the wait tone and stay in the gaps between cards on the page background. Wait connectors have 4.72:1 contrast in the light theme and 3.55:1 in the dark theme. Written waits remain when color is unavailable. An unreadable team scopes the count to readable teams and says that its questions are not counted. An incomplete question read adds an explicit note and uses an at-least count rather than a bare zero.

Desktop Canvas positions the same list with CSSOM inside a fixed, clipped surface frame. A single lead card contains its team name. Consultants sit beside the lead, and coders sit below in one column. Prompt text comes only from existing station marker evidence: confirmed, unconfirmed, or exactly `prompt state not reported`; missing evidence never becomes `no prompt`. One non-interactive edge layer draws 2px neutral connectors and 3px dashed wait connectors on the surface. Drag pans, and arrow keys pan only when the frame itself has focus. Control or Command with the wheel and a trackpad pinch zoom between 50 and 200 percent; a plain wheel scrolls the page. Plus and minus zoom and zero fits on the focused frame; card key input stays native. Initial Fit stays at or above 75 percent, while explicit Fit may reach 50 percent. The focused or nearest card is the publication anchor; Fit clears it. Stable card ids let the existing page focus restoration work after replacement. Resize refits a fitted chart and keeps a moved one. Only Canvas or List mode is stored. Print resets the stage transform and prints every card.

Desktop List renders a flat server table from the existing chart and Station facts. A non-team row shows its unread messages as muted metadata, and its panel gives a wake check and one way to message the seat: the message form for a base-root seat on the live page, else the command with a Copy button. With no team chart the same table stands under an Agents heading. Its filters cover all agents, needs a look, waiting on you, working, and idle. Rows open the same original article or coordinator section as Canvas. Phone, print, and no-script retain the nested tree and all articles.

Team panel behavior and fallbacks follow [PRODUCT.md](PRODUCT.md). Canvas and List keep one article tree and one set of owner controls, and add no data read.
