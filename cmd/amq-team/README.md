# amq-team

`amq-team` is an AMQ layer companion. Run it beside its matching `amq`
binary. It finds `amq` next to `amq-team` before searching `PATH`; keep that
fallback at the same version too. It manages teams above one shared AMQ
base root. Each team gets its own child session, repository, launch binding,
and conversation records. AMQ still owns messaging and launch execution; it
does not interpret team roles.

The first slice creates lead and coder worktrees, provisions the team session,
and prints exact commands through the launch `commands` backend. Run each
command in the displayed layout: lead on top, coders side by side below. It
does not control a terminal or stop processes.

```sh
amq-team new alpha --root /path/to/repo/.agent-mail --repo /path/to/repo \
  --coder pi:provider/model --coder pi:provider/other-model
amq-team list --root /path/to/repo/.agent-mail
```

Add `--json` for machine-readable records and commands. Team records and the
passive manifest live under `<base>/extensions/amq-team/`. Provider session
state and terminal bindings stay in the launch state of `<base>/<team>`.
