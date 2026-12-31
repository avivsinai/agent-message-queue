# amq-link adapter protocol

This reference is for programs that use the local companion protocol. Operators
should start with [Run an amq-link member](member.md).

## For adapter authors

The local side is `internal/bridge/linkipc`. Look up the service, queue path
and host with `ReadBindings` and `Table.Find`, or keep a `Registry` that
revokes its grants. `DialCompanion` calls the account's `~/.amq/link/link.sock`.
`ListenService` takes the service and the physical queue ID. Its socket in
the same directory is named `<service>-<tag>`, where the tag is the first
16 hexadecimal digits of SHA-256 of the queue ID. Both ends check that the
other runs as the same user. `Pending.Open` gives the adapter the full local
binding ID to check before it accepts. The resulting `net.Conn` supports
`CloseWrite` and `Reset`. Only an end of file is a complete exchange.

On the network the protocol is `/amq/<service>/1`. The caller sends version
1 and flags 0 (one byte each), length 32 (two bytes, big endian) and a
32-byte link ID. The receiver checks the service, authenticated peer and
link ID against the current map. It answers with one byte, 0 after the
local adapter accepts or a `linkipc.Refusal` code. Only 0 opens the caller's
stream for application data. All steps share the opening deadline.

Every nonzero byte is a refusal. Codes are 1 for an unsupported version,
2 for a malformed or truncated request, 3 for an unsupported service,
4 for an unknown binding, 5 for an expired request, 6 for an unavailable
service and 7 for a busy peer. The courier retries a busy peer without
counting a failure. For any other code, log its number, pass the byte to
the caller as `refused, unknown code N` and retry as for an unavailable
service.

The companions compute the link ID in memory. Hash these UTF-8 fields with
SHA-256, each preceded by its byte count as a four-byte big-endian integer.
Use `amq link id 1`, the two transport IDs in lexical order, the kind
(`project` or `session`), the project name and the session name (empty for
a base queue). The ID selects a link and grants no access on its own.
