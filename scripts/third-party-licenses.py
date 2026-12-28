#!/usr/bin/env python3
"""Write LICENSE-THIRD-PARTY.txt, which every release archive carries.

Run in the repository root. The file holds the license and NOTICE texts of each
module that a released program links on any released system, and those of Go. A
module without a license file is an error, so a release cannot omit its text.
"""

from __future__ import annotations

import json
import os
import pathlib
import re
import subprocess
import sys

OUTPUT = "LICENSE-THIRD-PARTY.txt"
OWN_MODULE = "github.com/avivsinai/agent-message-queue"
# The Go modules of this repository with the packages of their programs.
PROGRAMS = ((".", "./cmd/..."), ("cmd/amq-link", "."))
# The systems in .goreleaser.yaml. The linked modules differ between them.
SYSTEMS = [(goos, arch) for goos in ("darwin", "linux", "windows") for arch in ("amd64", "arm64")]

LICENSE_NAME = re.compile(r"(un)?licen[cs]e([-._].*)?|copying([-._].*)?", re.IGNORECASE)
NOTICE_NAME = re.compile(r"notice([-._].*)?", re.IGNORECASE)


def go(*args: str, **env: str) -> str:
    return subprocess.run(
        ["go", *args], check=True, stdout=subprocess.PIPE, text=True, env={**os.environ, **env}
    ).stdout


def linked_modules() -> dict[tuple[str, str], tuple[pathlib.Path, set[pathlib.Path]]]:
    """Map each module path and version to its directory and its linked packages."""
    modules: dict[tuple[str, str], tuple[pathlib.Path, set[pathlib.Path]]] = {}
    for goos, arch in SYSTEMS:
        for directory, packages in PROGRAMS:
            listing = go("-C", directory, "list", "-deps", "-json=Dir,Module", packages,
                         GOOS=goos, GOARCH=arch, CGO_ENABLED="0", GOWORK="off")
            decoder, position = json.JSONDecoder(), 0
            while position < len(listing.rstrip()):
                package, position = decoder.raw_decode(listing, position)
                position += 1  # The newline between two objects.
                module = package.get("Module")
                # A package of Go itself has no module.
                if module is None or module["Path"].startswith(OWN_MODULE):
                    continue
                module = module.get("Replace", module)
                root = pathlib.Path(module["Dir"])
                _, linked = modules.setdefault((module["Path"], module["Version"]), (root, set()))
                linked.add(pathlib.Path(package["Dir"]))
    return modules


def names(directory: pathlib.Path, pattern: re.Pattern[str]) -> list[pathlib.Path]:
    return sorted(p for p in directory.iterdir()
                  if pattern.fullmatch(p.name) and p.suffix != ".go" and p.is_file())


def texts(root: pathlib.Path, linked: set[pathlib.Path]) -> list[pathlib.Path]:
    """Return the license and NOTICE files that apply to the linked packages.

    A directory inside a module can hold code of another author with a license
    of its own, so each directory from the package up to the root counts.
    """
    if not names(root, LICENSE_NAME):
        raise SystemExit(f"error: no license file in {root}")
    directories = {root}
    for package in linked:
        while package != root:
            directories.add(package)
            package = package.parent
    return [path for directory in sorted(directories)
            for pattern in (LICENSE_NAME, NOTICE_NAME) for path in names(directory, pattern)]


def source_address(path: str, version: str) -> str:
    # The module proxy writes an upper-case letter as "!" and the lower-case one.
    escaped = re.sub("[A-Z]", lambda letter: "!" + letter[0].lower(), f"{path}/@v/{version}")
    return f"https://proxy.golang.org/{escaped}.zip"


def section(title: str, source: str, root: pathlib.Path, files: list[pathlib.Path]) -> bytes:
    text = f"\n{'=' * 78}\n{title}\nSource: {source}\n{'=' * 78}\n".encode()
    for file in files:
        text += f"\n--- {file.relative_to(root).as_posix()} ---\n\n".encode()
        text += file.read_bytes().rstrip() + b"\n"
    return text


def main() -> None:
    version, goroot = go("env", "GOVERSION", "GOROOT").splitlines()
    # Homebrew keeps the license of Go one level above GOROOT.
    go_root = next((d for d in (pathlib.Path(goroot), pathlib.Path(goroot).parent)
                    if names(d, LICENSE_NAME)), pathlib.Path(goroot))
    content = (
        "The AMQ programs contain Go and the modules below. Not every program contains\n"
        "every module. The source code of each one, also of those under the Mozilla\n"
        "Public License 2.0, is at its Source address.\n"
    ).encode()
    content += section(f"Go {version.removeprefix('go')}", f"https://go.dev/dl/{version}.src.tar.gz",
                       go_root, texts(go_root, set()))
    modules = linked_modules()
    for (path, module_version), (root, linked) in sorted(modules.items()):
        content += section(f"{path} {module_version}", source_address(path, module_version),
                           root, texts(root, linked))
    pathlib.Path(OUTPUT).write_bytes(content)
    print(f"{OUTPUT}: {len(modules)} modules and Go")


if __name__ == "__main__":
    try:
        main()
    except subprocess.CalledProcessError as error:
        sys.exit(f"error: {error}")
