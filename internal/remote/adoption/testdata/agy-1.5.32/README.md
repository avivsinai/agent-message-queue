# agy 1.5.32 native-adoption fixture

This is a privacy-scrubbed derivative of one real agy 1.5.32
per-conversation SQLite DB and transcript. The fixture preserves native proof
structure while replacing nonessential payloads with same-length synthetic
values. SQLite `VACUUM` removed old free-page text. The conversation UUID is a
fixed test UUID.

SHA-256:

- `conversations/11111111-1111-4111-8111-111111111111.db`: `0fe98ecfe047817de3e3cdc5ab3d87ac88aa7c3eb9a21504f446c6aa4a246a2c`
- `brain/11111111-1111-4111-8111-111111111111/.system_generated/logs/transcript.jsonl`: `a481ed7f0650a8f9a0a00c1cb680ca686b56fbd8d6ab6707556b42a63cf6a7f3`

The redactor replaced the zero no-parent UUID with a synthetic nonzero UUID.
The checked-in copy restores that no-parent marker to zero; production does
not special-case the synthetic marker. The metadata row is
`trajectory_metadata_blob.id = main`. Its complete protobuf message supplies
the single workspace URI and parent/root links. Redaction padding was trimmed
at protobuf tag boundaries. The two
transcript rows are a completed user input followed by `MODEL`,
`PLANNER_RESPONSE`, `DONE`.
