# Owner notifications

`amq-push` is an optional Web Push companion for Linux and macOS. It watches
the base queue and its sessions for new requests waiting on the owner and for
results of `amq owner follow` records. Nothing starts automatically. The
companion never answers a request or changes mail.

## Set up the two private origins

Use distinct private HTTPS origins for the subscription page and
[the board](../amq-board/README.md). Give the subscription page its own
origin. Forward the entire origin to `127.0.0.1:8787`, preserving the original
Host and Origin headers. Restrict access to your private network and disable
request path logging because the subscription URL contains a secret.
If the full link returns 404, check whether the proxy rewrites the Host header.

Run the board with its own `--proxy-origin`. Register a passkey for that
origin with `amq-board passkey add --address https://board.example.invalid`.
Test sign-in at `https://board.example.invalid/open/`. Supply only origins
without a path, query or fragment. The companion never needs the board page
token. Write each origin as the browser sends it, without `:443` and with an
ASCII host.

From the project directory, replace the queue path and both example origins
with your own values and run the companion in the foreground. `--root` is the
base queue, not a session folder.

```sh
amq-push serve --root .agent-mail --origin https://push.example.invalid \
  --board-origin https://board.example.invalid --port 8787
```

One machine name is enough, because another port is another origin. With
`tailscale serve` as the private proxy, for example:

```sh
tailscale serve --bg 8765                # https://my-mac.example.ts.net, the board
tailscale serve --bg --https=8443 8787   # https://my-mac.example.ts.net:8443, this page
amq-board serve --port 8765 --proxy-origin https://my-mac.example.ts.net   # second terminal
amq-push serve --root .agent-mail --origin https://my-mac.example.ts.net:8443 \
  --board-origin https://my-mac.example.ts.net --port 8787
```

Do not publish either port with `tailscale funnel`.

In a private terminal, run `amq-push link --show-secret`. Open that address
in a browser and choose **Turn on notifications**. On iPhone or iPad, add the
page to the Home Screen first, then open it there. To stop receiving notices,
choose **Turn off** on the same device.
If requests are already waiting or follow results are current, turning on
notifications sends one notice for both kinds together.

- `amq-push link` prints the origin with the secret withheld. Anyone with the
  full link and network access can see the page and register a device.
- `amq-push status` shows the known requests and follow results, what the last scan could not
  read, and each registered browser with its ID and push service. If the
  companion gave up on a notice, the browser's row shows when (UTC) until
  a later delivery succeeds or the browser is removed. This works even
  while the server is stopped.
- `amq-push test` signals all registered browsers. Each displays the current
  count, including zero. A notification opens the board's `/open/` sign-in.
- `amq-push remove ID` forgets one browser. Stop `amq-push serve` first. Use it
  when the log shows HTTP 400, 401 or 403 for the same ID each time. If that
  device still wants notices, choose **Turn off** and then **Turn on
  notifications** there. Opening the page alone registers the old address again.

## Privacy and delivery

By default the page, its data endpoint and the notification give only request
and follow-result counts. To include subjects and sender handles on every
subscribed device, including its lock screen, create a private file containing
`true`. Result details name the result message, never the promise body.

```sh
(umask 077 && printf 'true\n' > ~/.amq/push/details)
```

Write `false` to switch back. Each scan reloads the file. A missing file
disables details. A malformed or untrusted edit keeps the previous setting
and logs a warning. Bodies and answers stay in AMQ.

Every ten seconds the companion checks for new owner requests and follow
results within the same age window as `amq owner list`. A slow push service
does not delay the next scan. Each browser gets one signal for requests and
results found together, with at most one send in progress per browser.

The companion saves the request and follow IDs owed to each browser before
sending. A result produces one notice per device while its follow remains
unended; restarting the companion does not repeat a delivered result. If
delivery fails, it retries only that browser after 10 seconds, then doubles
the pause up to one hour, for at most 20 attempts. A new request or result
restarts the attempt count. Retries stop when none of the requests or results
in the notice remain current or the subscription expires. Older notices
without IDs stay due until delivery, the retry limit or an empty list. If the
process stops between delivery and recording the result, that browser can get
the signal again.

One message or mailbox folder that cannot be read, or a message that cannot be
matched, does not stop request notices. The page and the notice then say "At least
N requests waiting" for a positive count or "No known requests waiting. The
list is incomplete." The log, once per change, and `amq-push status` give the
number of such gaps, and `amq owner list --json` names them. A known request
that the scan may have missed stays in the count. A partial scan reconciles
each follow independently: a proved result still produces a notice, a proved
end removes it, and only a follow whose own evidence may be missing keeps its
previous row. If the base queue itself is unavailable, notices pause and the
page reports the count as unavailable.
Archiving a session with `amq session remove` clears its requests on the next
scan.

The browser's push service receives an empty request with delivery metadata
and a signature. Only Apple, Google, Microsoft and Mozilla push endpoints
are accepted. The browser fetches the count from the private page. If the
page is unreachable it displays a generic notice.

One account runs one listener, so it serves one project. `~/.amq/push/` (0700)
holds the private state and lock (0600). Keep the key, secret URL and up to 20
subscription addresses private. The state is bound to the original queue and
origins. To change them, stop the companion, move that directory to a protected
backup and subscribe again. Restart the listener after upgrading.
