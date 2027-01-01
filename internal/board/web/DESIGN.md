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
  placeholder: "#6B6962"
  divider: "#E5E1D6"
  row-line: "#EAE6DB"
  control: "#E5E1D6"
  field: "#908B7F"
  accent: "#C6613F"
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

The page uses a warm off-white ground and white records in one light theme. A pale sidebar holds the board name, the project name and the destinations; the queue mark stays the page icon, in ink with one terracotta line. Each primary view opens with its name and one prominent fact. Records share an edge across the header, navigation and content.

Inline disclosures reveal context in place. Source-quote line breaks and tabs are preserved where a quote survives; other control characters appear as escapes. Color supports written state: warnings explain missing coverage, and errors identify failed operations. Local font stacks and CSS carry the system without external assets.

**Key Characteristics:**
- One navigation list on every view and at every width: a sticky sidebar above 860px, and the same sidebar as one 56px bar above the page at 860px and below, its links and footer folded under a Menu button when the script runs.
- Readable titles, body text, and metadata at distinct sizes.
- Flat surfaces, fine dividers, ink links, and one rust for work that is stopped.
- Native inline disclosures and visible keyboard focus.
- HTML routes: Inbox, Work, Teams, Rules, Health, and Usage.
- Health is one column: a lead fact, then Problems, Sources, This computer, and
  Removable worktrees. Rules separates standing
  rules, owner instructions, and applied Tool permissions. Usage retains its
  measurements without inferred totals.
- Each colour has one meaning: ink is text, links and the primary action; rust is work that is stopped; green is good and live.
- Stage marks that fill as work advances: an empty circle for Backlog, a quarter, half, and three quarters for Ready, In progress, and In review, a full disc for Shipped, and a square for Blocked.
- Seat plates group by session, with a written state, evidence and activity. State glyphs accompany their labels.
- An index inside the Teams page selects one team. Only declared team sessions appear; a declared team lead is not required. Closed teams with a managed resume stay in the index and are marked Closed. JavaScript hides unselected articles; without it, every article remains visible for its index link. Team places conversation on the left and Mission, the latest team-lead report and Agents on the right. The coordinator supplies routing, not an extra card. Every non-human role except lead and coordinator is coder-class; a missing role is Unknown. Repo comes from the shared team record, falling back to the declared project name or base-root basename. Closed teams are not listed unless their managed launch can be resumed. The existing launch preview places Close team on a vacant team and Resume team on a closed managed team. A live or unverified team can ask its declared lead to close safely. Adding a seat to an existing team is not a board action. Mission quotes the earliest direct coordinator-to-team-lead or owner-to-team-lead message, preferring its subject to the first 160 body characters; both a cut window and the sender are named. The shared record also supplies the optional creation date; a closed team omits open since. Each cut thread names its retained message count and participants. With live owner authority and exactly one declared lead, an always-open Message card below the conversation uses the existing send.handle action for that child session. It has a rounded composer and a normal To: lead pill inside the card, but no heading above it or message-kind selector. The lead classifies messages. Section labels stay small and muted. Waits for you uses rust ink on a pale rust wash. Running keeps green and other Team state chips stay neutral. The creation date uses the reference `Jan 2, 2006` format. Static or seat-pinned boards do not show a composer. Owner questions matching a member's exact session and handle merge into the timeline by time. A latest discussion label and a waiting owner answer stay distinct. Waiting rows have a subtle warning edge and a plain Inbox link only when that view exists. Questions, messages and presence name their own source failures; absent tools and hook activity add no invented warning. Below 860 px the facts come first. Long messages retain an eight-line preview outside their disclosure. Native disclosures expand the bounded text without losing the chat reading position during view navigation. Unavailable launch facts and creation times are omitted rather than replaced with guesses.

## Colors

### Primary
Ink (`ink`) is text, links, the primary button and a chosen option. A link is ink with a 1px underline in the field grey; the underline turns ink under the pointer. Primary buttons use ink with ground text. The active tone marks the current destination.

Rust means that work is stopped: it waits for the owner, is over a limit, is old, or its agent does not run. Rust text has one token (`warning`, `#8A3A1C`), which the Inbox count and the Health words in the menu use; the rust mark is `accent` (`#C6613F`), which also draws the focus ring, and the wash is `warning-bg`. A link is never rust.

### Secondary
Warning ink and its pale background (`warning`, `warning-bg`) identify incomplete coverage and old observations. Error ink (`error`) marks failed copy and refresh states. Green (`good`) marks successful and working states, and is the live light: a green dot beside the word Live, a ring in the field grey while the page waits or is out of date, and an error dot when an update failed. These states also use words.

### Neutral
White rows sit on the warm ground. Fine outer dividers and lighter row rules separate records. The sidebar and selected navigation use their own quiet neutral tones. The field grey (`field`) is the border of a thing the owner types in or chooses (search, text boxes, the message box), and the ring of the light that is not live. Buttons keep the lighter line border, so a darker edge always says "type here". Placeholder text is `#6B6962`, 5.5:1 on a field.

**The Written State Rule.** State is stated in words; color reinforces the words.

## Typography

**Body Font:** Inter with system-ui and the local sans-serif fallback.
**Display Font:** Newsreader with Georgia and the local serif fallback.
**Label/Mono Font:** ui-monospace with SF Mono, Menlo, and Consolas fallbacks.

The type is plain and readable. View headings and card titles use the display face; body text explains the reason; metadata supplies context. Fonts are local stacks, with no network font download.

### Hierarchy
- Page headings use 32px at every width. Card titles use 24px with 1.25 line height at every width.
- Lead fact: one 17px sentence under the page heading (`.lead`), in body colour with its number phrase in ink at 600, at most 66ch.
- Title: 15px record titles and section headings support scanning.
- Body: 15px reasons and descriptions, with a repeated maximum line length of 66ch.
- Metadata: 13px ownership, age, source observations, and field labels.
- Control: buttons, tabs and disclosure labels use 15px. 14px is the menu's size. 12px is for pills and the small count or note beside a menu entry; the count beside a tab is 13px.
- Code: command fields and references. Every number uses tabular numerals, so a running age does not shift its line. Conventional-commit prefixes use Code as a small chip. Scrollbars and native controls take the theme (scrollbar colors, accent color).

**The Reading Size Rule.** Compact layouts reflow rows and controls without reducing body or metadata type.

## Layout

The shell aligns the sidebar, live status, and page content. The main element supplies the outer gutter: 40px above the page and clamp(16px, 4vw, 48px) at the sides at every width. Every page sits in one frame of 1180px, centered with automatic left and right margins, so the page title starts at the same place on every page. A reading page (Inbox, Rules, Usage, Health) keeps a 900px lane at the left edge of that frame; Work and Teams use the whole frame. Padding does not reduce those content widths.

At 860px and below, the sidebar stops being sticky and sits above the page with a bottom rule instead of a right rule. Its head is one 56px bar: "AMQ Board" or the configured display title in the display face on one line, the live light with one word (Live, Paused, Out of date, or Not updating), and a Menu button. The project name appears in the browser tab. The bar's words start at the page's left edge. With the script, the Menu button folds the links and the footer, so the page starts below the bar; the menu opens below the bar in one column. The button carries the Inbox count and `aria-expanded`; a link tap or Escape folds the links again. A failed-update line stays outside the fold and shows below the bar. Without the script the links stay open. There is no drawer or scrim at any width. At 600px and below, work rows become one column; copy actions keep their natural width. Metadata wraps and definition lists stack. Work rows use 18px by 20px padding on wide screens and 1rem on small screens. Shared spacing steps are in the frontmatter.

Teams shows one chart of the teams and a List of every seat (see Team Chart). Inbox groups Waiting, Answered, Between agents, and Messages under its tabs.

Without script, all views remain readable in document order. With script, one destination is shown at a time. Print shows all views and removes navigation and controls.

## Elevation & Depth

Depth comes from tone and borders. Work and source lists have a 1px divider border. Rows share one list container and are separated by 1px rules. Disclosed context uses a subtle inset surface. No shadows are defined.

**The Flat Surface Rule.** Use surface tones and fine dividers for grouping; the system has no shadows.

## Shapes

Controls and inset context have 10px corners; cards and list containers have a 14px radius. Buttons use a 1px line border, and inputs a 1px border in the field grey. Focus uses a 3px accent outline with a 3px offset. Buttons have one size with a 36px minimum height and 5px by 13px padding; chips and tabs have a 34px minimum height, and search and form fields have a 44px minimum height. Coarse pointers retain 44px control targets.

## Components

### Buttons
Outlined surface buttons use ink text. Primary buttons use an ink fill with ground text. A button with no box takes the link's underline. Hover uses the ink border, selected choices use the active tone, and a disabled control keeps its colors at 55% opacity. Copy success changes the label to Copied; failure uses error ink and opens the selectable command. There is no green success fill. Buttons, chips, tabs, and navigation ease their background and border over 140ms only when reduced motion is not requested. Chips and tabs are 13px pills; their counts read as part of the label, and the selected one takes the ink fill with ground text. Form buttons keep their natural width.

### Inputs / Fields
Search has a visible label, surface fill, field border, and full-size body type. Commands use a readonly, resizable monospace textarea at 14px (16px on coarse pointers) with a minimum height of 4.5rem. `field-sizing: content` grows command fields with their text up to 16rem, then scrolls; `rows` remains the fallback. Both retain visible focus.

### Navigation
The navigation is one list without group labels: Inbox, Work, Teams, Rules, Usage, and Health. The open teams stand under Teams, one 32px row each in line with its word, and each row opens that team's page; with no open team there is no row and no words. Inbox is the default. A view excluded by `pages` has no section, navigation link, or in-page link, and a route outside the active registry falls back to the landing view. The Inbox count is the only number in the menu. Health shows words ("2 need a look") only when a problem or a source needs a look, and nothing when all is well; no entry has a dot. The count and the words are 12px rust text at 600 at the right edge and are in the link's accessible name. The head sets "AMQ Board" or the configured display title in the display face at 600 and 21px. The project name appears in the browser tab. Links use 14px ink text with 16px icons and no underline. Hover and the current destination use the active fill, and the current link is weight 600. Links have a 36px minimum height. Every width uses the same sidebar. The sidebar footer has the live light with its words ("Live · updated 7 s ago"), or a failure reason with Try again, and the passkey line. There is no More menu, Appearance control, Refresh control, or session picker.

A tab row (`.tabs`) changes what a page shows: links on one line above a fine rule, the current one in ink at 600 with a 2px ink underline, and a muted 13px count (`.tab-count`). The address of a tab opens at the top of the page, as the address of a page does: on the first load, from a link, and after Back. Chips filter a list.

Inbox has four fragment routes: `#inbox` for Waiting, `#inbox/answered`, `#inbox/between`, and `#inbox/mail` for Messages. The server renders all four parts, and with no script each one shows below the last. The script shows the part that the address names and marks its tab current, as Work does; the kind chips and the team select narrow only the waiting items. Between agents separates open, replied, and not-assessed requests without adding them to owner counts. Existing answer, dialog, overrule, and signoff controls stay in their original server-rendered cards.

### Cards / Containers
A shared list surface groups work records; each row holds a title, a one-sentence summary clamped to two lines when the record has one, the reason, metadata, copy action, and Details. A conventional-commit prefix (feat, fix, and the like) is a quiet monospace chip on the subtle tone before the title, and the rest of the title is sentence-cased. Secondary source and agent lists use the same surface and divider treatment. Usage lists each agent's usage under By agent. An empty state is left-aligned: a 15px ink line and a muted sentence, padded like a row inside the list surface; search-empty feedback sits outside it. Health has no number cards: its lead fact says the count of problems and how many of its sources the board does not read in full, or that it reads them all. The menu's words count these together, from the same functions, so "16 need a look" is 1 prompt, 14 problems and 1 source. A prompt that only the owner can answer is counted apart ("1 prompt waits for you. 14 problems for the coordinator to fix."), by the rule that makes its agent wait for the owner on Teams and from the same moment; its problem row comes after the configured prompt wait. That row stands first in Problems and never goes under "more problems"; the limit of five open rows counts the other problems, and an opened "more problems" stays open on a live update. Health does not tell the owner that there is nothing to do: one line under the lead fact says to send a nudge if the coordinator has not seen its problems. A state that is normal, such as merges not released yet, is muted text; rust is for work that stopped. A Health problem row sets the state word in ink at 600 in its own 168px column, then the sentence and one short link; at 600px and below the state word stands above the sentence. Health Sources stays a table at every width, on the white list surface: a muted 13px header row, fine row rules, the source name as the row heading, and the note with its age on one line; a source that is read in full shows only its age. This computer and Removable worktrees rows put a name and its muted detail at the left and a state word or a Copy button at the right. Rules is one list surface for each group, with one row for each rule: the rule's words in ink, one muted line under them with the audience, the sender and the state word, and the row's buttons beside them above 600px and under them at 600px and below. A Rules explainer is a quiet disclosure with the definition and an example in ink, closed until the owner opens it; a group with no row says so in one short muted line. With no rule of any kind the page is one empty block that names the next steps, with no search box and no chips. Usage with no spend is one empty block in place of its two groups. An overdue instruction says "Overdue" in warning ink. A disclosure line is 44px high on a touch or narrow screen. Usage window choices are chips.

### Inline Disclosure
Details use the drawn chevron and keep source evidence and selectable commands in the reading flow. The detail body uses subtle fill and 1rem padding. No page has a coverage disclosure. A source that failed or was read in part counts in the Health words in the menu, and Health names each source with its state. A source that is not set up here reads "Not set up" in muted ink, and is not in the menu's count or the count of sources.

### Header
There is no header bar above 860px. The live light sits in the sidebar footer. The page is served with the light hidden and the script shows it, because a page with no script never updates. A screen-reader-only publication time sits in the sidebar. At 860px and below the bar carries the light and one word, and the footer folds with the menu. A failed poll shows one reason line and Try again, at every width and with the menu closed. There is no Refresh or Update button. A view heading takes focus after a view change; it shows the focus ring only for keyboard focus.

### Inbox
Inbox is a reading lane, the owner's queue. The Inbox heading is followed by one lead fact from the counts of the waiting items: "8 wait on you. 3 block work, and 2 are one-way doors." A part that is zero is left out. With nothing waiting the lead fact is "Nothing waits on you. Your last answer was 2 h ago.", and only the first sentence when the page holds no answer of the owner. At the right of the lead fact, and under it on a narrow page, the now-line links one figure of each other page in 13px: what needs a look (Health) and what is left in the first plan that Usage shows (Usage). Each figure is the one its page prints in the same render; a figure that is not known has no link. A page that cannot answer says so in one muted line under the lead fact. The tabs follow, with the shared underline: Waiting, Answered, Between agents and Messages, each with its count in muted text. The search box is at the right of the tab row; a phone has the tabs alone. A search narrows the rows of every tab with one rule: the waiting items, the answers and the decisions, the requests between agents, and the messages. Under a search the count of a list is the number of rows it shows, a list with no row left hides with its heading, and a closed "Show n more" opens while a row in it matches. A tab that the search leaves with no row says so in one line, for example "No answer matches.", beside a "Show all" button that clears the search. With nothing waiting, the lists that Waiting shows follow the same rule. When Waiting holds more than 7 items or the project has more than one team, one row of chips filters the waiting items by kind, and with more than one team a team select stands at its right; a short Inbox of one team has neither. The lead fact, the Waiting count and the menu count do not count plain messages. Waiting holds two lists, "Blocks work" (the drawn diamond in accent, the words in warning ink) and "Can wait", each under a 15px heading at 600 with its count in muted text. Under a chip, a team or a search the count is the number of rows the list shows. A list is one bordered 14px-rounded surface whose items part with a hairline; the oldest item is first. The first 25 items show; a note counts the rest and says that a kind or a team shows them. One item is open, the first. Every other item is a row of 64px: the title at 15px and 600, then one muted 13px line with the kind word (only when the item is not a question), the agent and its team, the age, and the gist of the answer ("recommends A, <label>", the two labels of a two-option item, "<n> options, no recommendation", or "asks for your words"), then the One-way door pill and a drawn chevron. An age over 24 hours reads "waits 6 days" in warning ink at 600. A press on a row opens the item in place with no motion and closes the item that was open; an item that holds an answer or shows a notice stays open. A live update keeps the open item, its choice and its typed words. The open item, top to bottom: the title in display type; a muted 13px byline with the agent in ink at 600, the team, "asked 5 h ago", and the reply-by time (in warning ink with "overdue" once the time has passed); the question text in body ink at a measure of 66 characters, the first four lines when it is long; two quiet ink links, "Read the whole question" and "Thread, <n> messages", each of which opens in place; "If you wait: …", the cost of a late answer; the options in the question's order, one bordered 12px-rounded box per option: "<letter> · <label>" in weight 600 (the same A, B, C the text view prints) with "recommended" beside it in good ink, then the option's summary in body ink, then For and Against in 13px body ink, an empty side omitted. On a page that can answer the two sides are columns beside the option, under the words "For" and "Against" that head the list once; at 600px and below each side is a line under the option with its word. "Why <agent> recommends it: …" stands inside the recommended option, under a hairline. On a page that can answer, the options are one native radio group: each box is a row with a 24px ring that holds its letter, and a press on a row chooses it and sends nothing. The chosen row has the ink border, a #F7F5EF fill and a filled ink ring, and "Recommended" is a pill on the good wash. The recommended option of a two-way question starts chosen; a one-way door starts with none. The last row is "Answer in your own words": its text box opens under the row when the row is chosen, and the "Request changes" row of a review does the same for the words that say what to change. On a read-only page the box is text. On a page that can answer, the card ends with the answer bar, the one control that sends: a primary button, "Send answer <letter>" or "Send your answer", and one sentence that says what it sends, to whom, and for how long the owner can undo. The bar stays at the bottom of the window while the options of its card are in view and run below the window; it does not show while only the card's title is in view. One state at a time shows in the place of the bar. Nothing chosen: the button is off and says "Choose an answer". Held: a 4px meter that runs down in a straight line, "Sending answer <letter> in <n> s", Undo (primary, with the focus) and Send now; the two buttons ignore a press in the first half second, because the second press of a double press lands on them. Sent: the card folds to one row with a drawn check and "You answered <letter> · <label> at <time>. Delivered to <agent>." Not sent, on the error wash: the title "Not sent", the reason and "Nothing reached <agent>.", then Try again and one Copy button for the chosen answer. When the question changed on the server, the same answer cannot go again: the notice says "The question changed. Reload the page." with no Try again and no Copy button. Not confirmed, on the warning wash: the board does not know if the answer arrived, the one control is "Copy the thread command", and the card gives no way to send again. Saved, not finished, on the warning wash: the board recorded the choice and did not finish the work, so the notice gives the board's reason, never "Nothing reached", and Try again shows only when the board says that the same step can finish it; the options stay open. A Try again that fails stays in this state with the new reason, and never says "Not sent". Answered in another place: the card folds to one row that says nothing was sent from this page, with "Show the answer". Try again exists only when nothing was sent, or when the board says that a saved choice can be finished. A one-way door has no hold and no undo. One sentence stands above its options, the door mark and "One-way door. This cannot be undone. The board asks for your passkey and sends at once."; its button is "Confirm <letter> with your passkey" or "Confirm your answer with your passkey", and its sentence ends "at once. There is no undo." While the passkey prompt is open the button is off and says "Waiting for your passkey…", the sentence says "Nothing is sent until you confirm.", and a Cancel link beside it closes the prompt and returns to the chosen answer. The words say "passkey", never the name of one device's reader, because the same page runs on a phone, a laptop and a security key. With no passkey set up for the address that shows the page, a warning notice stands in the place of the bar before any choice: "This answer needs a passkey. No passkey is set up here.", the setup command with "Copy the setup command", one Copy button for the terminal command of the chosen answer (off, and named "Choose an answer to copy its command", until an answer is chosen), and "Check again", which reads the passkey state from the board. A page that is out of date keeps the options and the typed words open and turns only the send off: the bar says "This page is out of date. Update it, then answer. Your choice and your words stay." and offers "Update the page", which runs the live update; a Not sent notice on such a page offers the same button in the place of Try again. On a two-way question a muted sentence above the bar offers "Tell <agent> you saw it", which sends a status and leaves the question open. The Details disclosure is a quiet link: above the options on an item with an answer bar, and at the end of every other item, where Copy buttons such as "Copy answer: <option>" follow it. A Copy button copies its command without showing it. No card shows a command, and no card has a Terminal commands section. A request without an answer command says why in muted words. The One-way door mark is a drawn 1.5px door outline (0.75rem wide by 1rem tall, with a quarter-width notch) in ink beside the written words, never colour alone. A one-way-door task folds its own row into the question that names it, and an open bead with the native human label is itself an Inbox card. Option boxes are the only bordered boxes inside a card; the door mark and the receipt check are drawn, and there are no icons. With no items, Waiting says "Agents ask here when a decision is yours. The count in the browser tab changes when one arrives." and then shows the lists of Answered in place: "Decided without you" and "Your last answers", both open. The Inbox adds no letter or number key. Tab moves between the rows and the controls, the arrows move in the radio group, Space and Enter press, Enter on the row of the open item goes to the send button, and Escape stops a held answer. A link to an Inbox item, such as Answer in Inbox on Teams, scrolls to the item and focuses its title.

Answered is its own part. It holds "Decided while you were away", then "Decided without you", then "Your last answers" for the last 12 hours, each under a 15px heading with its count. A decided row names the agent, what it chose and what it did not choose, and, while the owner can still overrule it, the Overrule control and the line "You can overrule until <time>.". "Your last answers" is one bordered list. Each row has the drawn check, the question at 500, and one muted 13px line: "You answered <answer>" with the answer in ink at 600, the age of the answer, and the receipt, "Read by <agent> <age>" or "Delivered to <agent>, not read yet". The first 5 rows show and "Show <n> more" opens the rest. A row with a thread opens in place, as an item does, and draws the last messages of the thread as formatted text, each with its sender, its kind and its time; "Copy the thread command" under the thread copies the command that prints the whole thread. A chat-settled question instead says "Settled in chat" and shows no receipt, because no answer was delivered. Another root or a missing receipt is never called read. With nothing answered or decided, the part says "No answered questions in the last 12 hours." Answered rows count nowhere: not in the Inbox count and not as messages.

Messages holds the plain messages in the owner's unread mail: a message asks nothing and has no answer control. The messages with one subject from one agent are one row, with the subject, the agent, the number of messages when there is more than one, and the age of the newest. A row opens in place and shows every message it holds, newest first, each with its age and its text. The search box narrows these rows too. Under the rows one muted line says to read the messages in a terminal, and counts the unread messages that have no row; "Copy read command" copies that command. The tab count is every unread message that is not dismissed. With no unread message the part says "No unread message." and what the tab is for.

On a live owner page an opened row has one outlined button under its texts: "Dismiss", or "Dismiss <n> messages" in a row of more than one. A closed row has none, so the owner sees the text first. A message that can still need the owner has no button. The result stands under the button, and the focus goes to the next row. A closed list "Dismissed (<n>)" under the read line holds the newest 20 dismissed messages in the same rows, each with "Bring back"; a line counts the older ones. With only dismissed messages the part says "Every message here is dismissed."

Away until uses a quiet outlined disclosure with a visible chevron.

### Work
Work shows each card of the project once, in the column of its stage. The heading is followed by one lead fact from the stage counts: how many cards are in work (Ready, In progress, and In review), then how many are blocked, then how many of these cards wait for the owner, then how many agents work without a card. Two tabs follow, Board and Done with the count of shipped cards; the address `#work-done` opens Done, and with no script both parts show, Done below the board. When a stored flow plan is available and enabled, a Plan section sits above the stage columns with the active constraint, open stage counts, one row per move, any project reminders, a closed disclosure for unknown inputs, and the snapshot age (with a stale-age warning first when old). One rule says which source the board did not read in full: a card source whose read failed, a tracker, a forge or an external provider that was read in part or not recently, a Claude task list or a Codex goal list whose read was degraded, and agent messages whose read failed. For each such source one line in the wait ink above the lists names it in the words Health has for it, says that some cards may be missing, and says when the cards of that source may be from an earlier read. A GitHub read whose only gap is the merged and closed items older than its floor misses no open card and gets no line. With no card in work and such a source, the lead says "The board could not read every source." and never "No card is in work." or "No cards yet."; the paragraph of source sentences follows the same rule and has no second sentence for that source. Blocked cards are one list above the columns: the card on the left, and on the right what it waits for when the model holds that fact. The lead, the Blocked heading and its chip give one count: every blocked card, also one that the list does not show. "Waits for you" is rust at 600 and links to the Inbox when the Inbox holds the item; "Waits for a card" names the first card that blocks it by its title, or by its ID when it has no title, then that card's stage when the card is on a list and, when a source records it, its time in that stage; a long ID wraps; "Waits for an agent" names an agent the card waits on that is not its own. The four columns are Ready, In progress, In review, and Shipped; each head has the stage mark, the name, and the count. Ready is numbered in the order of the list, and Backlog is a disclosure under it. Shipped is one list of the newest four cards, and when more shipped, the link "All 7 in Done" opens the Done tab. Merges that no release holds yet are one muted line at the end of that list, and the line is not counted as a card. Done is one list of every card shipped in the Shipped window, newest first, under one muted line that says the window ("Shipped in the last 7 days, newest first."); it ends with the same not-released line, and it says so when the board holds no card for an older shipped one. When the read of merged pull requests does not reach the whole Shipped window, the Shipped list and the Done list each end with one more muted line that says from when on the merges are read ("Shows merged pull requests since Dec 29, 14:00; older ones are not read."); the line has no warning ink and is not in the lead. A column that has no card says in one muted line what puts a card there, and a list that leaves cards out says how many. There are four columns above 1240px, two down to 861px, and one at 860px and below, where chips under the tab jump to each stage.

"Work without a card" is one list of the agents whose work no task records: an agent that holds an open request, with the subject, who asked, and when, and an agent that runs and owns no card. One request is one row. A request whose subject names a pull request that has a card, by its address or as `owner/repo#12`, is the work of that card and has no row; a bare `#12` names no repository and does not count. Such work has no stage, and the lead fact counts those agents. The list is below the columns, and above them when no card is in work. When no card is in work, one paragraph under the lead fact names each source from which the board holds no card: it is turned off, not set up, or read with its age, and a link opens Health. A source that has a card on the board, also a finished one in Done or one older than the Shipped window, is not named. A project whose board holds no card at all leads with "No cards yet."; when the only cards are finished ones older than the Shipped window, the lead is "No card is in work."

A card has a 15px headline at 500: the card's sentence in plain words when it has one, else the tracker title. One muted 13px line holds the reference, a pull request number or a task ID, and then the tracker title, on one line: a long title is cut and the reference is not. The pull request is the one that decides the stage, and other open pull requests of the card are counted after it ("PR #20 and 1 more"). The next line is the agent's handle with a dot and the state word that Teams uses; a state that stops the work (off, stalled, at a limit, a model error, a prompt) is rust at 600, and an agent with no report has a handle and no dot. A card that waits for the owner has the line "Waits for you" in the wait ink at 600, with the link "Answer in Inbox" when the Inbox holds the item; such a card is never in the Backlog disclosure. The time line is the stage and the time in it ("In progress 3 h"), and it is printed only from a time at which the card entered the stage: the recorded start of a task, or the time of a review request between agents. A task that is not started has only the time of its last edit, so it has no time line. No source records when a pull request left draft or was sent for review, so a card with an open pull request shows the open age of the pull request that it names and says so ("PR open 14 h"). A card with a pull request ends with the review and check words of the pull request that decides the stage, and one more line for each other open pull request with failed checks or requested changes. A shipped row has the headline, the agent, and how long ago it shipped. A fact the board does not hold has no line: the page prints no limit, no usual time, and no word for a missing fact. An age reads "39 s ago", "3 min ago", "2 h ago", or "3 d ago" on this page and in the shell.

### Cost
Cost is a reading lane of sentences and three real tables. What is left in each plan leads the total card: one block for each account, an account with a reading of what is left first, each reading one sentence with a 4px meter beside it on the desktop and under it on the phone. The machine total follows as one lead sentence with the dollars in ink; a history that is still being read says so in one sentence of body size, with no stand-in for the total. An account with a limit that it reached counts as an account with a reading. An account with no reading of what is left and no reached limit is one row: its name, then the reason on the same line on the desktop. Beside its name an account says "signed in now" when it is the login of a home of its program; every other account has no such word and the same ink. The project's cost follows as one lead sentence that keeps its "at least". A sentence that makes that figure a lower bound (session files that were not read, tokens of a model with no price) stays in view under it and is never inside a fold. The sentences on how the figures are counted (what the tables count, the price date, cache writes with no recorded lifetime) fold into "About these figures" at the foot of the card. The setup hint for an account with no billing kind folds into one disclosure at the foot of the card: each account's name, its setting key as text, and a Copy button for the key. A fold on this page keeps the state that the owner gave it when a new snapshot arrives. Meters use neutral ink above 25 percent, warning ink and “Low” at 25 percent or less, and error ink and “Critical” at 10 percent or less. The billing-kind table aligns 5 h and 7 d values and puts qualifications below each row; the token line of a figure is a muted line under it, and the name of a kind never breaks inside the word. Per-provider accounts follow. Older snapshots keep the list-price sentence. "By agent", "By model" (over the longest window, 7 d) and "Turns a mail alert started" are `<table>` elements of four columns each, one under the other at the full lane width, with column header cells with scope and a row header cell for the model or agent, on the list surface with fine row rules. Numbers are right-aligned tabular figures. The Share column is a number with a 4px bar under it: the subtle track and a fill in the neutral `control` tone, drawn as an inline SVG rectangle so no style attribute is needed. A share is a measurement, so it is never accent, and a row with no price has no share: its cell is empty. A model id or a handle never breaks inside itself. The agent cell holds the handle and one muted line with the session and harness. A cost cell holds one figure; what qualifies it (tokens with no price, a lower bound, the amount that the program recorded, after the word "recorded") is a muted line under it. A window with no token reads "no use" in muted ink in the place of its figure, in a table cell and in the token line of an internal account; "$0.00" is only for tokens whose price is zero. A cell of an internal account counts the tokens of its column's window and does not repeat the window's name; in the model table the Tokens column holds them, so the cost cell of an internal model is empty. A model with no use in the window has an empty token cell. A column name is one line. In the agent table a lower bound reads "or more: some files not read". In the mail-alert table it reads "or more", because there it comes from tokens with no price, a session that was not measured or the prompt cap; the line under that table says so when a row has the mark; alert turns with no figure say "no price", and a row with no alert turn has an empty cell. With a 5 h window the agent table has one cost column. Context and cache readings fold into "Context and cache by agent" under the table, a table of its own with header cells; its cache-write column splits by cache lifetime only where the record names one. With one billing kind in the fleet, the model rows do not repeat it; with more than one, each model row names its kind. Agent rows list by cost, and the account's other sessions follow last in muted ink, their line naming the session count and the account. Each account's name is in ink and weight 600 and each limit sentence is on its own line; a reached limit uses warning ink with its words. There is no chart, sparkline, or ring. A table wider than the lane scrolls inside its own container; at 600px and below each table row becomes a definition list, each figure on one line with its column's name: the name on the left in muted ink, the figure on the right, and the lines that qualify it under the figure.

Account groups use the provider as a heading, with a separate row for each account and its recorded limit text. Where typed plan-window data is available, place a labeled meter beside the remaining percentage and reset time. Use muted ink for secondary spend; every account has the same ink. A missing reading takes a line of text without a meter.

### Models
Usage ends with Models, one comparison table for delivered-task outcomes, with its notes above it. A page with no spend shows its one empty block and no Models section only when the model history is complete and holds no model row, no task without attribution, no unmatched message and no note. Each model row names the team and task size and its count of delivered tasks, then shows confirmed, first pass, mean rework rounds, takeover, escapes, false done, and cost per accepted task. Every metric carries its delivered-task count. Zero is a measurement; a null measurement is the word **unavailable**. Partial cost names its lower bound.

Top miss types open in an inline disclosure beneath their model. Examples show task, short commit, verdict, severity, brief, team, and repository. A repository path becomes a directory label. One line under the table gives the window, the coverage note, and the unmatched-message rate. On a narrow screen the table scrolls sideways in its own region.

## Text view

The terminal text, not the page, opens with the owner’s Inbox, the fleet Floor, a compact Flow, the list-price cost, and the sources that failed, are stale, or were read in part. A named view gives the detail for one question.

## Do's and Don'ts

### Do:
- Do keep command text selectable and show a written copy result.
- Do use inline disclosure for evidence and secondary context.
- Do preserve readable type when the layout becomes one column.

### Don't:
- Don't use color alone to identify status.
- Don't spend the accent on stage tones, links or navigation; rust marks work that is stopped, and the accent draws the focus ring.
- Don't use font glyphs for flag and observation marks; draw them in CSS with one 1.5px stroke so they match the stage marks and CI shapes.
- Don't add flight-strip cells or condensed micro-labels. Seats appear as cards on the Team chart, where each seat keeps its native link; other views stay as reading rows.
- Don't hide the keyboard focus outline.

## Team Chart

Teams opens the List. One Chart and List switch sits in the Teams header and remembers the last choice in this browser. With no script or no chart, the List shows and no switch. The chart is one nested list. The summary is the lead fact of the page and leaves out a count of zero: it counts every row of the List, unique by session and handle, then one count for each state chip, so the counts add up to the total; a folded seat counts only as old and has no second state count. With agents on no team it names the split ("9 agents: 8 in 2 teams, 1 not on a team"). A team that has no chart is a team in the menu, so the List names it for its agents and the summary counts it. One rule says who waits for you, an open question, a review request or a prompt in the agent's terminal: the summary, the waits pill, the Waiting on you filter and the rust state word all use it. The legend is one line and uses only state words present in the model. Existing station tones style the cards. Neutral connectors use the control tone; waiting connectors use the wait tone and stay in the gaps between cards on the page background. Wait connectors have 4.72:1 contrast in the light theme and 3.55:1 in the dark theme. Written waits remain when color is unavailable. An unreadable team scopes the count to readable teams and says that its questions are not counted. An incomplete question read adds an explicit note and uses an at-least count rather than a bare zero.

Canvas positions the same list with CSSOM inside a clipped surface frame. The frame is as high as the fitted chart, up to the height the style sheet gives it. A single lead card contains its team name. Consultants sit beside the lead, and coders sit below in one column. Prompt text comes only from existing station marker evidence: confirmed, unconfirmed, or exactly `prompt state not reported`; missing evidence never becomes `no prompt`. One non-interactive edge layer draws 2px neutral connectors and 3px dashed wait connectors on the surface. Drag pans, and arrow keys pan only when the frame itself has focus. Control or Command with the wheel and a trackpad pinch zoom between 50 and 200 percent; a plain wheel scrolls the page. Plus and minus zoom and zero fits on the focused frame; card key input stays native. Initial Fit stays at or above 75 percent, while explicit Fit may reach 50 percent. The focused or nearest card is the publication anchor; Fit clears it. Stable card ids let the existing page focus restoration work after replacement. Resize refits a fitted chart and keeps a moved one. Only Canvas or List mode is stored. Print resets the stage transform and prints every card.

The List renders a flat server table from the existing chart and Station facts. A fact that the board did not record or count is a word ("model not recorded", "not recorded", "not counted"), and an agent with no task says "No task"; an empty cell means only that there is nothing. An agent last seen 7 days ago or more folds into one line under the table that opens to name it, with its session when a name repeats. A row never folds while its agent waits for the owner, needs a look, or has a task or unread mail. A filter opens the fold, an opened fold stays open on a live update, and print shows its rows. A very long agent name wraps in the List, and a very long source name wraps on Health, so the State column stays in view. A non-team row shows its unread messages as muted metadata. When more than one row has the same agent name, each of these rows names its AMQ session as muted metadata under the name. A non-team seat that asks the owner something reads "waits for you", counts under Waiting on you, and its panel lists its questions and reviews with Answer in Inbox. Its panel gives a wake check and one way to message the seat: the message form for a base-root seat on the live page, else the command with a Copy button. With no team chart the same table stands under an Agents heading. Its filters cover all agents, needs a look, waiting on you, working, and idle, and each counts the state word its rows show, so a filter and the summary give one number. One overlap stays: an agent measured as stalled, at a limit or on a model error is under Needs a look also while it waits for you. The legend belongs to the chart, so the List hides it. With no script the List is the page, and the view switch and filters are not shown. Rows open the same original article or coordinator section as Canvas. Print shows the view on the screen, with the agent names of the List, and all articles.

Team panel behavior and fallbacks follow [PRODUCT.md](PRODUCT.md). Canvas and List keep one article tree and one set of owner controls, and add no data read.
