# Grok dialog guard

Reference for `amq wake`. Dialog holds for Grok prompts. Return to [Wake operations](../wake-operations.md).

## Dialog guard (Grok prompts)

AMQ has no Grok dialog hook. Grok reports its prompts in the same terminal
status (OSC 7501), but only after its terminal answers Grok's status query
(`OSC 7501 ; ?`). tmux and most terminals do not answer it. So when stdin is a
terminal, and stdout and stderr are terminals too, `amq coop exec grok` runs
Grok on a pseudo-terminal and acts as Grok's terminal for this query: it
answers with the states and kinds it reads, using the query's own
terminator, and does not pass the query on, so the outer terminal cannot
answer a second time. The answers go out on
their own, so a Grok that does not read its input cannot stop its own
output: one answer waits, and further ones are dropped. The first answer,
and the first drop or failure, are logged in `.wake.log`. A Grok whose
output goes to a file or a pipe starts directly, as before, and keeps the
plain doorbell. The relay passes the rest of Grok's output through
unchanged and keeps the marker in step with the status. A Grok that sends no
status changes nothing: no marker is written and the doorbell stays plain.
The startup line still says `dialog guard: plain`, because it cannot know
whether Grok will report.

- **Open.** `blocked` with kind `permission`, `question` or `auth` (sign-in)
  opens the marker. Grok's `working` does not: a Grok turn keeps the plain
  doorbell, as it has without the status. A record with an `id` is a
  child's, such as a subagent's. Its prompt shows in the same terminal, so
  its `blocked` holds too, also while Grok's own record says `working`.
  A repeated `blocked` report of a prompt already held changes only the
  marker's file time, so its age is the time since Grok last reported the
  prompt, and the wake does not read a new prompt.
- **Close.** Each record closes on its own: `working` (the prompt was
  answered), `done`, `idle` or `error` for that record, or a `clear` of it
  or of its parent. Grok's own `idle`, `done`, `error` or `clear` (no
  `id`) closes all records: its turn ended, also for a subagent whose record
  Grok never closed. So does Grok's exit. The marker stays while any record holds. The
  marker records the relay process (`amq coop exec`) as its host, so the
  wake removes a marker that a killed relay left once that process is gone.
  The doorbell rings within 2 seconds of the last close.
- **Not covered.** Another `blocked` kind changes nothing and is logged
  once. A marker Grok has not renewed for 10 minutes reads as closed, also
  while the prompt is still open: the doorbell can then answer it. A
  status or query inside a DCS, SOS, PM or APC string, such as tmux's
  passthrough wrapper, is the outer terminal's and is not read; CAN or SUB
  ends such a string, as in a terminal, even inside tmux's wrapper, where
  tmux may keep it as data. CAN or SUB inside a status or a query cancels
  it, as in a terminal: it passes through unread, and the text after it
  shows. A string that never ends hides
  later statuses until an `ESC \`. A Grok that wraps its query for tmux
  gets no answer, so its seat keeps the plain doorbell. Only the plain query
  (`OSC 7501 ; ?`) is answered, not a form with parameters. While one
  prompt closes and another stays open, the held notice can name the kind
  of the closed one. A subagent prompt still open after Grok's own turn
  ended would get the doorbell. Output Grok
  shows as it is, such as a file's raw bytes, can carry a false status. A
  managed launch and `amq coop exec --no-wake` run no relay.
