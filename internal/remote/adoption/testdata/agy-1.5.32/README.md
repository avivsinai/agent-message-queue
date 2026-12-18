# agy 1.5.32 native-adoption fixture

This is a privacy-scrubbed derivative of one real agy 1.5.32
per-conversation SQLite DB and transcript. The fixture preserves native proof
structure while replacing nonessential payloads with same-length synthetic
values. SQLite `VACUUM` removed old free-page text. The conversation UUID is a
fixed test UUID.

SHA-256:

- `conversations/11111111-1111-4111-8111-111111111111.db`: `c4dae77c5ab60745f2ea71dc34c9927a254bbe928b485e36bc85ce6f86d3dd94`
- `brain/11111111-1111-4111-8111-111111111111/.system_generated/logs/transcript.jsonl`: `a481ed7f0650a8f9a0a00c1cb680ca686b56fbd8d6ab6707556b42a63cf6a7f3`

The DB uses WAL journal mode and has no `-wal` or `-shm` sidecar, matching a
cleanly exited real conversation. Metadata field 3 retains its captured
nonzero UUID and is opaque to production. Only fields 5 and 6 prove parent or
root links. The metadata row is `trajectory_metadata_blob.id = main`. Its
complete protobuf message supplies the single workspace URI. Redaction
padding was trimmed at protobuf tag boundaries. The two
transcript rows are a completed user input followed by `MODEL`,
`PLANNER_RESPONSE`, `DONE`.
