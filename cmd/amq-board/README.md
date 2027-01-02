# amq-board

Use `amq-board` to see the work, owner requests, health, usage, and history of
one project's fleet. It reads AMQ and the other configured sources into a
published snapshot. The terminal, JSON, HTML, and live-page views read that
snapshot instead of acquiring sources on every read.

The board helps you observe and operate a fleet. It does not replace the lead
that assigns work, the agents that do it, or the tracker that owns task state.

## When you do not need it

You do not need the board to send messages, drain an inbox, or dispatch work.
Use `amq` for those tasks. You also do not need a login service for a one-time
look: initialize and sync the board, then run `amq-board` or export one file.
Skip the board entirely when you have no need for a fleet-wide view.

## Quick start

Install the companions, then run these commands from the project directory:

```sh
brew install avivsinai/tap/amq
amq-board sync --init
amq-board sync --watch
```

In another terminal, choose the face you need:

```sh
amq-board                         # concise terminal view
amq-board --json                  # full model, schema amq/board/v3
amq-board --html --out board.html # one self-contained page
amq-board serve                   # live page on localhost
amq-board open                    # macOS: reuse or start the service, then open the page
amq-board check                   # floor problems; exit 6 when any exist
```

`sync --init` explicitly creates the board store. `sync --watch` reacts to
local changes and periodically reconciles the sources. Ordinary views request
a refresh from an installed watcher when needed; they do not acquire sources
themselves. `serve` prints the local page address on a terminal. Service and
piped output name its private discovery record instead.

For automatic startup and optional owner notifications, use
[Run board services](../../docs/board/service.md#login-service). To open the
page from a phone on your private network, follow
[Private HTTPS proxy](../../docs/board/service.md#private-https-proxy) and
[Register owner passkeys](../../docs/board/owner-access.md).

## Choose a task

| Task | Topic page |
| --- | --- |
| Read terminal, JSON, and page views | [Board views](../../docs/board/views.md) and [Live page](../../docs/board/page.md) |
| Create, close, or resume a team | [Teams](../../docs/board/teams.md) |
| Answer the owner Inbox or manage standing orders | [Owner requests](../../docs/board/owner-requests.md) |
| Inspect floor problems and send notifications | [Fleet health](../../docs/board/fleet-health.md) |
| Export tasks or Prometheus metrics | [Exports](../../docs/board/exports.md) |
| Inspect cost, usage, and model outcomes | [Usage and models](../../docs/board/usage.md) |
| Inspect delivery, reviews, and task history | [History](../../docs/board/history.md) |
| Configure sources and display settings | [Sources and configuration](../../docs/board/sources.md) |
| Install or inspect the watch and page services | [Services](../../docs/board/service.md) |
| Understand storage and recover an interrupted publication | [State and publication](../../docs/board/publication.md) |
| Read retained legacy state | [Compatibility](../../docs/board/compatibility.md) |

## Limits

The board never writes its task sources. A view can be stale or have incomplete
coverage; read its freshness and source status before you act on it. The board
does not infer that a process is running. It reports stopped only when doctor
proves that a managed seat's process has ended.

The live server listens on localhost. Its token URL grants the authority of
the page to anyone who can reach it. Keep a private proxy private, and protect
one-way answers with a passkey. See [Live page](../../docs/board/page.md) and
[Owner access](../../docs/board/owner-access.md).

Local-model suggestions and on-demand request classification are not
supported. See [Compatibility](../../docs/board/compatibility.md).

For installation options, see [Install AMQ](../../INSTALL.md). For the complete
command syntax, run `amq-board --help` or use the generated
[CLI reference](../../docs/cli.md). The [documentation index](../../docs/README.md)
links the board topics beside the rest of AMQ.

## Old README anchors

These pointers keep deep links to the former long README working. Each anchor
leads to the page that now owns the topic.

<a id="export-tasks"></a> [Export tasks](../../docs/board/exports.md#export-tasks)
<a id="export-metrics"></a> [Export metrics](../../docs/board/exports.md#export-metrics)
<a id="passkey-setup"></a> [Passkey setup](../../docs/board/owner-access.md#passkey-setup)
<a id="the-one-screen-terminal-view"></a> [The one-screen terminal view](../../docs/board/views.md#the-one-screen-terminal-view)
<a id="selectors"></a> [Selectors](../../docs/board/views.md#selectors)
<a id="new-team"></a> [New team](../../docs/board/teams.md#new-team)
<a id="the-card"></a> [The card](../../docs/board/views.md#the-card)
<a id="flow"></a> [Flow](../../docs/board/views.md#flow)
<a id="inbox"></a> [Inbox](../../docs/board/owner-requests.md#inbox)
<a id="away-periods"></a> [Away periods](../../docs/board/owner-requests.md#away-periods)
<a id="decisions"></a> [Decisions](../../docs/board/owner-requests.md#decisions)
<a id="floor"></a> [Floor](../../docs/board/fleet-health.md#floor)
<a id="team"></a> [Team](../../docs/board/teams.md#team)
<a id="coders"></a> [Coders](../../docs/board/views.md#coders)
<a id="cost"></a> [Cost](../../docs/board/usage.md#cost)
<a id="usage-of-several-computers"></a> [Usage of several computers](../../docs/board/usage.md#usage-of-several-computers)
<a id="status"></a> [Status](../../docs/board/views.md#status)
<a id="requests"></a> [Requests](../../docs/board/owner-requests.md#requests)
<a id="standing-orders"></a> [Standing orders](../../docs/board/owner-requests.md#standing-orders)
<a id="work-dispatch"></a> [Work dispatch](../../docs/board/views.md#work-dispatch)
<a id="models"></a> [Models](../../docs/board/usage.md#models)
<a id="check-the-floor"></a> [Check the floor](../../docs/board/fleet-health.md#check-the-floor)
<a id="notify-floor-problems"></a> [Notify floor problems](../../docs/board/fleet-health.md#notify-floor-problems)
<a id="retro"></a> [Retro](../../docs/board/history.md#retro)
<a id="ask-routes"></a> [Ask routes](../../docs/board/history.md#ask-routes)
<a id="delivery-outcomes"></a> [Delivery outcomes](../../docs/board/history.md#delivery-outcomes)
<a id="propose-an-owner-review-audit"></a> [Propose an owner review audit](../../docs/board/history.md#propose-an-owner-review-audit)
<a id="escaped-fix-lineage"></a> [Escaped-fix lineage](../../docs/board/history.md#escaped-fix-lineage)
<a id="compare-two-periods"></a> [Compare two periods](../../docs/board/history.md#compare-two-periods)
<a id="review-cycles"></a> [Review cycles](../../docs/board/history.md#review-cycles)
<a id="assign-a-measured-fix"></a> [Assign a measured fix](../../docs/board/history.md#assign-a-measured-fix)
<a id="tasks"></a> [Tasks](../../docs/board/history.md#tasks)
<a id="sources-and-configuration"></a> [Sources and configuration](../../docs/board/sources.md#sources-and-configuration)
<a id="the-page"></a> [The page](../../docs/board/page.md#the-page)
<a id="serve-and-login-service"></a> [Serve and login service](../../docs/board/service.md#serve-and-login-service)
<a id="blocking-question-popup"></a> [Blocking-question popup](../../docs/board/service.md#blocking-question-popup)
<a id="private-https-proxy"></a> [Private HTTPS proxy](../../docs/board/service.md#private-https-proxy)
<a id="owner-link"></a> [Owner link](../../docs/board/service.md#owner-link)
<a id="login-service"></a> [Login service](../../docs/board/service.md#login-service)
<a id="publication-and-recovery"></a> [Publication and recovery](../../docs/board/publication.md#publication-and-recovery)
<a id="withdrawals"></a> [Withdrawals](../../docs/board/compatibility.md#withdrawals)
<a id="local-suggestions-and-on-demand-classification"></a> [Local suggestions and on-demand classification](../../docs/board/compatibility.md#local-suggestions-and-on-demand-classification)
