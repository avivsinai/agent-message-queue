#!/usr/bin/env python3
"""Live two-container proof for amq-zap demo. Needs Docker, Go and a Unix PTY.

Regression coverage for agent-message-queue-csdt.26's first live failure: the
long-running demo parent must not block its own transfer, and no slot index
may escape into either account's real AMQ home. This boundary proof uses real
processes, SSH and Git; unit fakes cannot establish those properties.
"""
import json
import os
from pathlib import Path
import pty
import re
import secrets
import select
import subprocess as sp
import sys
import tempfile
import time

REPO = Path(__file__).resolve().parents[3]
TAG = "zap-demo-test-" + secrets.token_hex(6)
A, B = "alpha", "beta"
USER = {A: "sender", B: "receiver"}
C = {h: TAG + "-" + h for h in USER}
HOME = {h: "/home/" + USER[h] for h in USER}
SSH = ["ssh", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", USER[B] + "@" + B]
DOCKERFILE = """FROM debian:trixie-slim
RUN apt-get -o Acquire::Retries=2 update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -yq --no-install-recommends git openssh-client openssh-server ca-certificates && rm -rf /var/lib/apt/lists/* /etc/ssh/ssh_host_* && mkdir -p /run/sshd
"""
BOOT = r'''set -eu
umask 022
u=$1
useradd -m -s /bin/sh -p '*' "$u"
install -m 700 -o "$u" -g "$u" -d "/home/$u/.ssh"
tr -d '-' </proc/sys/kernel/random/uuid >/etc/machine-id
ssh-keygen -q -t ed25519 -N '' -f /run/server_key
exec /usr/sbin/sshd -D -e -f /dev/null -h /run/server_key -o PermitRootLogin=no \
 -o PasswordAuthentication=no -o KbdInteractiveAuthentication=no -o AllowUsers="$u" \
 -o DisableForwarding=yes -o AuthenticationMethods=publickey
'''


def require(ok, why):
    if not ok:
        raise RuntimeError(why)


def run(*cmd, data=None, limit=120, allow_failure=False, cwd=None, env=None):
    out = sp.run(cmd, input=data, stdout=sp.PIPE, stderr=sp.PIPE, timeout=limit, cwd=cwd, env=env)
    if not allow_failure and out.returncode:
        raise RuntimeError(f"{cmd[0]} failed ({out.returncode})\n" +
                           (out.stdout + out.stderr).decode(errors="replace")[-4000:])
    return out


def scratch_dir():
    common = Path(run("git", "rev-parse", "--git-common-dir", cwd=REPO).stdout.decode().strip())
    if not common.is_absolute():
        common = REPO / common
    project = common.resolve().parent
    return project.parent / (project.name + "-wt-scratch")


def docker(*args, **kw):
    return run("docker", *args, **kw).stdout.decode().strip()


def argv(h, root=False):
    args = ["docker", "exec", "-i"]
    if not root:
        args += ["--user", USER[h], "--workdir", HOME[h], "--env", "HOME=" + HOME[h]]
    return [*args, C[h]]


def call(h, *cmd, root=False, data=None):
    return run(*argv(h, root), *cmd, data=data).stdout.decode().strip()


def sh(h, script, *args, **kw):
    return call(h, "sh", "-ec", script, "demo", *args, **kw)


def provision(h, folder):
    docker("run", "-d", "--pull=never", "--network", TAG, "--network-alias", h,
           "--hostname", h, "--name", C[h], TAG, "sh", "-c", BOOT, "start", USER[h])
    info = json.loads(docker("inspect", C[h]))[0]
    require(not info["Mounts"] and not info["HostConfig"]["PortBindings"] and
            list(info["NetworkSettings"]["Networks"]) == [TAG], "unexpected network or mounts")
    for _ in range(100):
        if run(*argv(h, True), "test", "-f", "/run/server_key.pub", allow_failure=True).returncode == 0:
            break
        time.sleep(.1)
    require(call(h, "cat", "/proc/1/comm", root=True) == "sshd", h + " sshd failed to start")
    for name in ("amq", "amq-bridge", "amq-zap"):
        docker("cp", str(folder / name), C[h] + ":/usr/local/bin/" + name)
        call(h, "chmod", "755", "/usr/local/bin/" + name, root=True)
        actual = call(h, name, "version" if name == "amq-bridge" else "--version")
        require("dev" in actual.split(), actual)
    require(call(h, "hostname") == h and call(h, "id", "-un") == USER[h] and
            sh(h, 'echo "$HOME"') == HOME[h], "host identity")


def trust():
    call(A, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", ".ssh/id_ed25519")
    pub = call(A, "cat", ".ssh/id_ed25519.pub")
    remote = call(B, "cat", "/run/server_key.pub", root=True)
    sh(B, "umask 077; cat >.ssh/authorized_keys", data=(pub + "\n").encode())
    sh(A, "umask 077; cat >.ssh/known_hosts", data=(B + " " + remote + "\n").encode())
    require(call(A, *SSH, "hostname; id -un") == B + "\n" + USER[B], "SSH peer mismatch")
    print("PASS two isolated hosts and a real pinned SSH connection")


def poison_git():
    # An inherited repository pin must not select this existing staged work.
    sh(A, "git init -q -b main existing; printf 'keep staged\\n' >existing/staged.txt; git -C existing add staged.txt")
    before = sh(A, "git -C existing status --porcelain")
    require(before == "A  staged.txt", "unexpected staged fixture: " + before)
    for h in USER:
        sh(h, "mkdir poison-hooks; printf '#!/bin/sh\\nprintf fired >\"$HOME\"/hook-fired\\n' >poison-hooks/pre-commit; chmod 700 poison-hooks/pre-commit")
        sh(h, "git config --global core.hooksPath \"$HOME/poison-hooks\"; git config --global commit.gpgSign true; git config --global gpg.program /bin/false")
        call(h, "git", "config", "--system", "core.hooksPath", HOME[h] + "/poison-hooks", root=True)
        call(h, "git", "config", "--system", "commit.gpgSign", "true", root=True)
    return before


def demo():
    before = poison_git()
    master, slave = pty.openpty()
    cmd = argv(A)
    cmd[2] = "-it"
    cmd[-1:-1] = ["--env", "GIT_DIR=" + HOME[A] + "/existing/.git",
                  "--env", "GIT_WORK_TREE=" + HOME[A] + "/existing"]
    job = sp.Popen([*cmd, "sh", "-c", "umask 022; exec amq-zap demo \"$@\"", "demo", USER[B] + "@" + B],
                   stdin=slave, stdout=slave, stderr=slave)
    os.close(slave)
    buf = b""
    answered = False
    try:
        end = time.monotonic() + 180
        while job.poll() is None:
            require(select.select([master], [], [], max(0, end - time.monotonic()))[0],
                    "demo timeout: " + buf.decode(errors="replace"))
            try:
                part = os.read(master, 65536)
            except OSError:
                part = b""
            if part:
                sys.stdout.buffer.write(part)
                sys.stdout.buffer.flush()
                buf += part
                require(len(buf) < 2_000_000, "demo output overflow")
            if not answered and b"Pin both hosts? [y/N]" in buf:
                # This is an independent read while the command waits for the
                # person. The printed remote fingerprint must equal it.
                fp = sh(B, 'amq-bridge peer line --root "$HOME"/zap-demo-*/project/.agent-mail --fingerprint')
                host_id_mode = sh(B, 'stat -c %a "$HOME"/zap-demo-*/project/.agent-mail/bridge/host-id')
                require(host_id_mode == "600", "remote host-id is not private under umask 022: " + host_id_mode)
                prompted = re.findall(rb"^remote host=\S+ fingerprint=([a-z0-9]+) \(as reported over the dial;", buf, re.MULTILINE)
                require(len(prompted) == 1, "pairing prompt fingerprint line missing or ambiguous")
                require(prompted[0].decode() == fp, "pairing prompt fingerprint differs from independent remote read: " + fp)
                print("PASS pairing fingerprint matched an independent remote read and host-id mode 600")
                os.write(master, b"y\n")
                answered = True
        require(job.wait(10) == 0, "amq-zap demo failed")
        require(answered, "pairing prompt was not answered")
    finally:
        os.close(master)
        if job.poll() is None:
            job.kill()
            job.wait()
    text = buf.decode(errors="replace").replace("\r", "")
    require("PARKED_DIVERGED refused the changed closed copy" in text, "closed-copy proof missing")
    require("PASS: the project moved there and back" in text, "final PASS missing")
    require(sh(A, "git -C existing status --porcelain") == before, "existing staged repository changed")
    for h in USER:
        leftovers = sh(h, "find \"$HOME\" -maxdepth 1 -name 'zap-demo-*' -print")
        require(leftovers == "", "demo directory remains on " + h + ": " + leftovers)
        result = run(*argv(h), "test", "!", "-e", HOME[h] + "/amq-zap-demo", allow_failure=True)
        require(result.returncode == 0, "obsolete shared demo parent exists on " + h)
        result = run(*argv(h), "test", "!", "-e", HOME[h] + "/hook-fired", allow_failure=True)
        require(result.returncode == 0, "poisoned Git hook fired on " + h)
        escaped = sh(h, "if [ -d \"$HOME/.amq/zap/slots\" ]; then find \"$HOME/.amq/zap/slots\" -maxdepth 1 -name 'zap????????????.json' -print; fi")
        require(escaped == "", "demo slot escaped into the real AMQ home on " + h + ": " + escaped)
    print("PASS public command round trip, Git isolation and complete demo cleanup")


def main():
    os.umask(0o022)
    print("Run", TAG)
    scratch = scratch_dir()
    scratch.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix="zap-demo-proof-", dir=scratch) as d:
        folder = Path(d)
        arch = {"aarch64": "arm64", "arm64": "arm64", "x86_64": "amd64", "amd64": "amd64"}[
            docker("info", "--format", "{{.Architecture}}")]
        env = dict(os.environ, GOOS="linux", GOARCH=arch, CGO_ENABLED="0")
        for name in ("amq", "amq-bridge", "amq-zap"):
            run("go", "build", "-trimpath", "-buildvcs=false", "-o", str(folder / name), "./cmd/" + name,
                cwd=REPO, env=env, limit=180)
        try:
            docker("build", "--pull=false", "-q", "-t", TAG, "-", data=DOCKERFILE.encode(), limit=300)
            docker("network", "create", "--internal", TAG)
            require(docker("network", "inspect", "--format", "{{.Internal}}", TAG) == "true",
                    "not an isolated network")
            for h in USER:
                provision(h, folder)
            trust()
            demo()
        finally:
            for h in USER:
                docker("rm", "-f", C[h], allow_failure=True)
            docker("network", "rm", TAG, allow_failure=True)
            docker("image", "rm", TAG, allow_failure=True)
            require(not any(n in docker("ps", "-a", "--format", "{{.Names}}").splitlines()
                            for n in C.values()), "test container left behind")
            require(TAG not in docker("network", "ls", "--format", "{{.Name}}").splitlines(),
                    "test network left behind")
            print("Removed both container targets and the test network")


if __name__ == "__main__":
    try:
        main()
    except Exception as exc:
        print("STOPPED", str(exc))
        sys.exit(1)
