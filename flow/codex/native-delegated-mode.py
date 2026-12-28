"""Offline smoke. Observe the mode of a disposable Codex turn before any model replies."""
import json
import os
from pathlib import Path
import subprocess
import tempfile
import time

adapter = Path(__file__).with_name("delegated-mode.mjs").resolve().as_uri()
with tempfile.TemporaryDirectory(prefix="cenci-codex-mode-") as raw:
    root = Path(raw).resolve()
    home = root / ".codex"
    home.mkdir()
    env = dict(PATH=os.environ["PATH"], HOME=str(root), CODEX_HOME=str(home))
    args = ["codex", "exec", "--skip-git-repo-check", "--sandbox", "read-only",
            "--ignore-user-config", "--web-search", "disabled",
            "-c", 'model_provider="fixture"', "-c", 'model_providers.fixture.name="fixture"',
            "-c", 'model_providers.fixture.base_url="http://127.0.0.1:1/v1"',
            "-c", 'model_providers.fixture.wire_api="responses"', "-m", "fixture",
            "Mode probe. Do not use any tools."]
    with subprocess.Popen(args, cwd=root, env=env, stdin=subprocess.DEVNULL,
                          stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL) as client:
        try:
            for _ in range(40):
                time.sleep(0.1)
                if client.poll() is not None:
                    raise SystemExit("Codex exited before exposing active turn metadata")
                files = list(home.glob("sessions/*/*/*/rollout-*.jsonl"))
                if not files:
                    continue
                [file] = files
                env["CODEX_THREAD_ID"] = file.stem[-36:]
                probe = subprocess.run(["node", "--input-type=module", "-e",
                                        f"import {{ delegatedMode }} from {json.dumps(adapter)};"
                                        "console.log(await delegatedMode());"],
                                       cwd=root, env=env, capture_output=True, timeout=5)
                if probe.returncode == 0 and probe.stdout == b"default\n":
                    print("Active native Codex Default turn verified without a model response.")
                    break
            else:
                for file in files:
                    for row in file.read_text().splitlines():
                        item = json.loads(row)
                        payload = item.get("payload", {})
                        print(item["type"], payload.get("type"), payload.get("collaboration_mode_kind"),
                              (payload.get("collaboration_mode") or {}).get("mode"), bool(payload.get("turn_id")))
                raise SystemExit("No usable active turn mode evidence")
        finally:
            if client.poll() is None:
                client.terminate()
            try:
                client.wait(timeout=2)
            except subprocess.TimeoutExpired:
                client.kill()
                client.wait(timeout=2)
