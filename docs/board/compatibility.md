# Read legacy board state

*Reference.*

## Withdrawals

Existing snapshots retain withdrawal adoptions read-only. Exact adopted keys
stay cancelled and their withdrawal evidence remains available. There is no
new import command and no migration of the existing state.

## Local suggestions and on-demand classification

Local-model suggestions and on-demand request classification are not
supported; `amq-board suggest`, `amq-board suggestions`,
`amq-board adopt-suggestion`, `amq-board ignore-suggestion`, and
`amq-board classify` exit 2 with the named reason. The deterministic `amq thread settle` plus the configured
task trackers carry the same facts without a model calling into the board
state. Old published snapshots that still carry `suggestions` or
`request_labels` fields read with the same keys ignored; a board.json
that still names a `suggestions.endpoint`, `suggestions.model`, or
`suggestions.digest` block warns once and applies the rest of the
configuration.
