# Owner notifications

`amq-push` is an optional Web Push companion for Linux and macOS. It watches
the base queue and its sessions for new requests waiting on the owner. Nothing
starts automatically. The companion never answers a request or changes mail.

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
token.

From the project directory, replace the queue path and both example origins
with your own values and run the companion in the foreground.

```sh
amq-push serve --root .agent-mail --origin https://push.example.invalid \
  --board-origin https://board.example.invalid --port 8787
```

In a private terminal, run `amq-push link --show-secret`. Open that address
in a browser and choose **Turn on notifications**. On iPhone or iPad, add the
page to the Home Screen first, then open it there. To stop receiving notices,
choose **Turn off** on the same device.

- `amq-push link` prints the origin with the secret withheld. Anyone with the
  full link and network access can see the page and register a device.
- `amq-push status` shows registered browsers and the last complete request
  count on disk. It works while the server is stopped.
- `amq-push test` signals all registered browsers. Each displays the current
  count, including zero. A notification opens the board's `/open/` sign-in.

## Privacy and delivery

By default the page, its data endpoint and the notification give only a count.
To include subjects and sender handles on every subscribed device, including
its lock screen, create a private file containing `true`.

```sh
(umask 077 && printf 'true\n' > ~/.amq/push/details)
```

Write `false` to switch back. Each scan reloads the file. A missing file
disables details. A malformed or untrusted edit keeps the previous setting
and logs a warning. Bodies and answers stay in AMQ.

Every ten seconds the companion checks for new owner requests within the
same age window as `amq owner list`. Requests found together produce one
signal per device. The companion records pending IDs before sending, so a
restart does not repeat a notification. If a send fails or the process stops
during delivery, that signal may be lost. An incomplete scan preserves the
previous records and the page reports the count as unavailable. Archiving
a session with `amq session remove` clears its requests on the next complete
scan. Other sessions continue to receive notifications.

The browser's push service receives an empty request with delivery metadata
and a signature. Only Apple, Google, Microsoft and Mozilla push endpoints
are accepted. The browser fetches the count from the private page. If the
page is unreachable it displays a generic notice.

One account runs one listener. `~/.amq/push/` (0700) holds the private
state and lock (0600). Keep the key, secret URL and up to 20 subscription
addresses private. The state is bound to the original queue and origins.
To change them, stop the companion, move that directory to a protected
backup and subscribe again. Restart the listener after upgrading.
