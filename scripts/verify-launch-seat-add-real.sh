#!/bin/bash
# Run the real coder-add command against a scratch managed team.
set -euo pipefail

repo=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd -P)
selector=${1:-all}
case "$selector" in tmux|ghostty|all) ;; *) echo "usage: $0 [tmux|ghostty|all]" >&2; exit 2 ;; esac

run_backend() (
  backend=$1
  unset AM_ROOT AM_BASE_ROOT AM_ROOT_ID AM_BASE_ROOT_ID AM_SESSION AMQ_GLOBAL_ROOT AM_ME TMUX
  # Keep the tmux socket below the Unix socket path limit on macOS.
  scratch=$(mktemp -d "/tmp/amq-seat-add-${backend}.XXXXXX")
  scratch=$(CDPATH= cd -- "$scratch" && pwd -P)
  project="$scratch/project"
  base="$project/.agent-mail"
  root="$base/demo"
  bin="$scratch/bin"
  state="$scratch/provider-state"
  amq="$bin/amq"
  mkdir -p "$project/.amq" "$project/.worktrees" "$bin" "$state" "$scratch/home" "$scratch/xdg-state" "$scratch/xdg-config"

  export GOMODCACHE="$(cd "$repo" && go env GOMODCACHE)" GOCACHE="$(cd "$repo" && go env GOCACHE)"
  export HOME="$scratch/home" XDG_STATE_HOME="$scratch/xdg-state" XDG_CONFIG_HOME="$scratch/xdg-config"
  export AMQ_NO_UPDATE_CHECK=1 NO_COLOR=1
  export PATH="$bin:$PATH"

  base_amq() { env -u AM_BASE_ROOT -u AM_SESSION AM_ROOT="$base" "$amq" "$@"; }
  session_amq() { AM_ROOT="$root" AM_BASE_ROOT="$base" AM_SESSION=demo "$amq" "$@"; }
  session_trusted() {
    AM_ROOT="$root" AM_BASE_ROOT="$base" AM_SESSION=demo python3 - "$project" "$@" <<'PY'
import os, pty, select, subprocess, sys, time
cwd, argv = sys.argv[1], sys.argv[2:]
master, slave = pty.openpty()
proc = subprocess.Popen(argv, cwd=cwd, stdin=slave, stdout=slave, stderr=slave, env=os.environ, close_fds=True)
os.close(slave)
# The only expected prompt is the exact-subject trust confirmation. Input is
# buffered by the pty until the command reads it. A different second prompt
# times out instead of receiving an invented approval.
os.write(master, b"y\n")
deadline = time.monotonic() + 180
try:
    while True:
        if time.monotonic() > deadline:
            proc.kill()
            raise SystemExit("real command timed out: " + " ".join(argv))
        ready, _, _ = select.select([master], [], [], 0.2)
        if ready:
            try:
                data = os.read(master, 65536)
            except OSError:
                break
            if not data:
                break
            sys.stdout.buffer.write(data)
            sys.stdout.buffer.flush()
        elif proc.poll() is not None:
            break
    proc.wait()
finally:
    os.close(master)
if proc.returncode:
    raise SystemExit(proc.returncode)
PY
  }

  cleanup() {
    status=$?
    for handle in demo-lead demo-1 demo-2; do : > "$state/$handle.stop"; done
    if [[ -f "$root/meta/launch/binding.json" ]]; then
      (cd "$project" && session_amq launch close --session demo --stop --wait 10s --json) || true
    fi
    if [[ "$backend" == tmux ]]; then
      env -u TMUX TMUX_TMPDIR="$scratch/tmux" tmux kill-server >/dev/null 2>&1 || true
    fi
    echo "$backend scratch: $scratch" >&2
    return "$status"
  }
  trap cleanup EXIT

  echo "== $backend: build and launch scratch team =="
  (cd "$repo" && go build -o "$amq" ./cmd/amq)
  provider="$bin/claude"
  cat > "$provider" <<'SH'
#!/bin/sh
case "${1:-}" in
  --version) echo "1.0.0 (Claude Code)"; exit 0 ;;
  --help) echo "--session-id <uuid> --resume [value]"; exit 0 ;;
esac
state=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd -P)/../provider-state
me=${AM_ME:-unknown}
printf '%s\n' "$$" > "$state/$me.pid"
printf '%s\n' "$*" >> "$state/$me.argv"
while [ ! -f "$state/$me.stop" ]; do /bin/sleep 0.1; done
SH
  chmod 0700 "$provider"
  git init -q "$project"
  git -C "$project" config user.email test@example.invalid
  git -C "$project" config user.name "AMQ live verification"
  python3 - "$project" "$base" "$root" "$backend" <<'PY'
import json, pathlib, sys
project, base, root, backend = sys.argv[1:]
p = pathlib.Path(project)
(p / ".amqrc").write_text(json.dumps({"root": base}) + "\n")
config = {"schema": 1, "default_session": "demo", "layout": {"type": "columns"}, "agents": [
    {"handle": "demo-lead", "adapter": "claude", "command": ["claude", "--model", "old-model"], "resume_policy": "resume"},
    {"handle": "demo-1", "adapter": "claude", "command": ["claude", "--model", "old-model"], "resume_policy": "resume"},
]}
(p / ".amq" / "launch.json").write_text(json.dumps(config, indent=2) + "\n")
(p / ".amq" / "launch.local.json").write_text(json.dumps({"schema": 1, "launcher_preference": [backend, "commands"]}) + "\n")
PY
  git -C "$project" add .amqrc .amq/launch.json .amq/launch.local.json
  git -C "$project" commit -q -m fixture
  base_amq init --root "$base" --agents user
  base_amq session create --root "$base" demo
  session_amq init --root "$root" --agents demo-lead,demo-1
  if [[ "$backend" == tmux ]]; then
    mkdir -p "$scratch/tmux"
    export TMUX_TMPDIR="$scratch/tmux"
    unset TMUX
  fi
  (cd "$project" && session_trusted "$amq" launch --session demo --launcher "$backend")
  (cd "$repo" && go run ./scripts/testdata/seed_launched_team.go "$base" demo "$project" old-model)

  for handle in demo-lead demo-1; do
    deadline=$((SECONDS + 30))
    while [[ ! -s "$state/$handle.pid" ]]; do
      [[ $SECONDS -lt $deadline ]] || { echo "$handle did not start" >&2; exit 1; }
      sleep 0.1
    done
  done
  lead_before=$(<"$state/demo-lead.pid")
  coder_before=$(<"$state/demo-1.pid")
  declaration="$project/.amq/launch.json"
  record="$base/extensions/amq-team/teams/demo.json"
  binding="$root/meta/launch/binding.json"
  roster="$root/meta/config.json"
  dry_before=$(cksum < "$declaration"; cksum < "$record"; cksum < "$binding"; cksum < "$roster"; find "$root/agents" -maxdepth 1 -mindepth 1 -type d | sort; find "$project/.worktrees" -maxdepth 1 -mindepth 1 2>/dev/null | sort)

  echo "== $backend: dry run writes nothing =="
  (cd "$project" && session_amq launch seat add --session demo --model new-model --expect-n 2 --dry-run --json)
  dry_after=$(cksum < "$declaration"; cksum < "$record"; cksum < "$binding"; cksum < "$roster"; find "$root/agents" -maxdepth 1 -mindepth 1 -type d | sort; find "$project/.worktrees" -maxdepth 1 -mindepth 1 2>/dev/null | sort)
  [[ "$dry_after" == "$dry_before" ]] || { echo "dry run changed scratch state" >&2; exit 1; }

  if [[ "$backend" == tmux ]]; then
    panes_before=$(tmux list-panes -a -F '#{pane_id} #{pane_pid}' | sort)
    windows_before=$(tmux list-windows -a -F '#{window_id}' | wc -l | tr -d ' ')
  else
    terminals_before=$(python3 - "$binding" <<'PY'
import json, sys
b=json.load(open(sys.argv[1])); print(sum(bool(r.get("agent")) for r in b["resources"]["resources"]))
PY
)
  fi

  echo "== $backend: real add =="
  (cd "$project" && session_trusted "$amq" launch seat add --session demo --model new-model --expect-n 2 --json)
  deadline=$((SECONDS + 30))
  while [[ ! -s "$state/demo-2.pid" ]]; do
    [[ $SECONDS -lt $deadline ]] || { echo "demo-2 did not start" >&2; exit 1; }
    sleep 0.1
  done
  [[ $(<"$state/demo-lead.pid") == "$lead_before" && $(<"$state/demo-1.pid") == "$coder_before" ]] || { echo "sibling provider PID changed" >&2; exit 1; }
  [[ -d "$project/.worktrees/demo-coder-2" ]] || { echo "new worktree is missing" >&2; exit 1; }

  if [[ "$backend" == tmux ]]; then
    panes_after=$(tmux list-panes -a -F '#{pane_id} #{pane_pid}' | sort)
    windows_after=$(tmux list-windows -a -F '#{window_id}' | wc -l | tr -d ' ')
    [[ $((windows_after - windows_before)) -eq 1 ]] || { echo "tmux window delta is not one" >&2; exit 1; }
    python3 - "$panes_before" "$panes_after" <<'PY'
import sys
before=dict(line.split() for line in sys.argv[1].splitlines())
after=dict(line.split() for line in sys.argv[2].splitlines())
assert len(after) == len(before) + 1, (before, after)
assert all(after.get(k) == v for k, v in before.items()), (before, after)
PY
  else
    python3 - "$binding" "$terminals_before" <<'PY'
import json, sys
b=json.load(open(sys.argv[1])); agents=[r.get("agent") for r in b["resources"]["resources"] if r.get("agent")]
assert len(agents) == int(sys.argv[2]) + 1, agents
assert "demo-2" in agents and len(set(agents)) == len(agents), agents
PY
  fi

  base_amq team list --json > "$scratch/teams.json"
  python3 - "$scratch/teams.json" <<'PY'
import json, sys
data=json.load(open(sys.argv[1])); team=next(t for t in data["teams"] if t["session"] == "demo")
assert [c["handle"] for c in team["coders"]] == ["demo-1", "demo-2"], team
PY
  session_amq who --json | grep -q demo-2
  session_amq wake check --me demo-2 --json > "$scratch/wake.json"
  python3 - "$scratch/wake.json" <<'PY'
import json, sys
w=json.load(open(sys.argv[1]))
assert w.get("live_wake") is True, w
assert not w.get("startup_hold") and not w.get("delivery_hold"), w
PY

  echo "== $backend: retry adds no second coder =="
  (cd "$project" && session_trusted "$amq" launch seat add --session demo --model new-model --expect-n 2 --json)
  [[ $(<"$state/demo-lead.pid") == "$lead_before" && $(<"$state/demo-1.pid") == "$coder_before" ]] || { echo "retry changed a sibling provider" >&2; exit 1; }
  if [[ "$backend" == tmux ]]; then
    [[ $(tmux list-panes -a -F '#{pane_id}' | wc -l | tr -d ' ') -eq $(printf '%s\n' "$panes_after" | wc -l | tr -d ' ') ]] || { echo "retry added a tmux pane" >&2; exit 1; }
  fi
  base_amq team list --json > "$scratch/teams-retry.json"
  python3 - "$scratch/teams-retry.json" <<'PY'
import json, sys
data=json.load(open(sys.argv[1])); team=next(t for t in data["teams"] if t["session"] == "demo")
assert [c["handle"] for c in team["coders"]] == ["demo-1", "demo-2"], team
PY
  if [[ "$backend" == tmux ]]; then
    echo "== tmux: dead layout refuses without a relaunch =="
    dead_declaration=$(cksum < "$declaration")
    tmux kill-server
    if (cd "$project" && session_trusted "$amq" launch seat add --session demo --model third-model --expect-n 3 --json) > "$scratch/dead-layout.out" 2>&1; then
      echo "dead layout add succeeded and relaunched the roster" >&2
      exit 1
    fi
    grep -q 'amq launch.*first' "$scratch/dead-layout.out" || { echo "dead layout refusal has no launch-first remedy" >&2; exit 1; }
    [[ $(cksum < "$declaration") == "$dead_declaration" ]] || { echo "dead layout changed the declaration" >&2; exit 1; }
    [[ ! -e "$state/demo-3.pid" ]] || { echo "dead layout started demo-3" >&2; exit 1; }
    echo "PASS tmux: dead-layout refusal"
  fi
  echo "PASS $backend: add, roster, record, wake, sibling PIDs, retry, dry run"
)

ran=0
if [[ "$selector" == tmux || "$selector" == all ]]; then
  if command -v tmux >/dev/null 2>&1; then run_backend tmux; ran=1
  else echo "SKIP tmux: tmux is not installed" >&2; fi
fi
if [[ "$selector" == ghostty || "$selector" == all ]]; then
  if [[ $(uname -s) != Darwin || ! -d /Applications/Ghostty.app ]]; then
    echo "SKIP Ghostty: macOS Ghostty is unavailable" >&2
  elif [[ ${AMQ_SEAT_ADD_GHOSTTY:-0} == 1 ]]; then
    # The running Ghostty app supplies its own shell PATH. Opt in only from a
    # test-owned instance whose PATH resolves claude to this script's fake.
    run_backend ghostty; ran=1
  else
    echo "SKIP Ghostty: set AMQ_SEAT_ADD_GHOSTTY=1 only in a test-owned Ghostty with the scratch provider on its shell PATH" >&2
  fi
fi
[[ $ran -eq 1 ]] || { echo "no real backend ran" >&2; exit 1; }
