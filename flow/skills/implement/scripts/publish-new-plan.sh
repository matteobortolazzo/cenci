#!/usr/bin/env bash
# Publish only the validated private candidate of a new coordinated Claude
# run. The digest is computed before publication, never from a later reread.
set -euo pipefail

[[ $# == 3 ]] || { echo 'expected ticket, slug and private plan path' >&2; exit 2; }
root="$(pwd -P)" || exit 1
common="$(git rev-parse --path-format=absolute --git-common-dir)" || exit 1
[[ $common == "$root/.git" ]] || { echo 'use the main checkout root' >&2; exit 1; }

python3 -I - "$@" <<'PY'
import fcntl
import hashlib
import json
import os
import re
import secrets
import stat
import subprocess
import sys

ticket, slug, candidate = sys.argv[1:]
if (not re.fullmatch(r"[1-9][0-9]*", ticket)
        or not re.fullmatch(r"[A-Za-z0-9._-]+", slug) or ".." in slug or slug == "."
        or not os.path.isabs(candidate)):
    sys.exit("invalid plan identity or candidate path")

try:
    private = os.open(os.path.dirname(candidate), os.O_DIRECTORY | os.O_NOFOLLOW)
    info = os.fstat(private)
    if info.st_uid != os.getuid() or info.st_mode & 0o077:
        sys.exit("expected a private run directory")
    source = os.open(os.path.basename(candidate), os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK,
                     dir_fd=private)
    with os.fdopen(source, "rb") as f:
        info = os.fstat(source)
        if not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid() or info.st_nlink != 1:
            sys.exit("invalid private plan")
        data = f.read((1 << 20) + 1)  # Match Watch's plan inventory ceiling.
    if not 0 < len(data) <= (1 << 20):
        sys.exit("empty or oversized plan")
    digest = hashlib.sha256(data).hexdigest()

    # Copy to the destination filesystem, then link the complete file
    # exclusively. An existing file or symlink wins even in a race.
    plans = os.open(".plans", os.O_DIRECTORY | os.O_NOFOLLOW)
    # Serialize the inventory check and link, including different slugs for
    # the same ticket. Directory locks leave no lock files in the inventory.
    # The CLI owns discovery, including broken and ambiguous ticket claims.
    fcntl.flock(plans, fcntl.LOCK_EX | fcntl.LOCK_NB)
    result = subprocess.run(["cenci", "pipeline", "plan-check", ticket],
                            capture_output=True, check=True, timeout=30)
    check = json.loads(result.stdout)
    state = check.get("pipeline") if isinstance(check, dict) else None
    if (not isinstance(state, dict) or check.get("decision") != "none"
            or check.get("warnings") != [] or state.get("stage") != "prepared"
            or any(state.get(k) for k in ("worktreePath", "branch", "prUrl", "prNumber"))):
        sys.exit("new plan no longer safe to publish, stop and rediscover")
    name = ".coordinated-" + secrets.token_hex(16)
    fd = os.open(name, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600, dir_fd=plans)
    try:
        with os.fdopen(fd, "wb") as f:
            f.write(data)
        os.link(name, f"{ticket}-{slug}.md", src_dir_fd=plans, dst_dir_fd=plans,
                follow_symlinks=False)
    finally:
        os.unlink(name, dir_fd=plans)
except FileExistsError:
    sys.exit("plan already exists, stop and rediscover")
except (subprocess.SubprocessError, ValueError):
    sys.exit("could not verify plan inventory")
except OSError:
    sys.exit("could not safely publish plan, check actual state before any retry")
print(digest)
PY
