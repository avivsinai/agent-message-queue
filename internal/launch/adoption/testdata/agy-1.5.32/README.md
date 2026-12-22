# agy 1.5.32 native-adoption fixture

This is a privacy-scrubbed derivative of one real agy 1.5.32
per-conversation SQLite DB and transcript. SQLite `VACUUM` removed old
free-page text. Nonessential payloads were replaced with same-length synthetic
values.

SHA-256:

- `conversations/11111111-1111-4111-8111-111111111111.db`: `c4dae77c5ab60745f2ea71dc34c9927a254bbe928b485e36bc85ce6f86d3dd94`
- `brain/11111111-1111-4111-8111-111111111111/.system_generated/logs/transcript.jsonl`: `a481ed7f0650a8f9a0a00c1cb680ca686b56fbd8d6ab6707556b42a63cf6a7f3`

Real structure retained:

- SQLite header, 32768-byte page size, incremental auto-vacuum, `user_version`
  1, and schema.
- WAL journal mode (header bytes 18-19 are `02 02`) with no `-wal` or `-shm`
  sidecar, matching a cleanly exited real conversation.
- Protobuf tag order and wire types, field 2 timestamp, and field 25.
- The `trajectory_metadata_blob.id = main` row and one-workspace shape. Only
  fields 5 and 6 prove parent or root links. Field 3 is opaque to production.

Synthetic content:

- Every UUID, including fields 3 and 6, `trajectory_id`, and `cascade_id`.
  Field 3 holds a synthetic nonzero UUID in place of the captured one.
- Workspace URIs in fields 1.1, 1.2, and 7, fields 8 and 18, step payloads,
  transcript content, and model name.

Redaction padding was trimmed at protobuf tag boundaries. The two transcript
rows are a completed user input followed by `MODEL`, `PLANNER_RESPONSE`,
`DONE`.
