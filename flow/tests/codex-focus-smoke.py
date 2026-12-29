"""Opt-in real Codex and Herdr Core with a private test home and loopback model."""
import http.server
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import threading
import time

route = Path(__file__).resolve().parents[1] / "skills/orchestrate/scripts/route.mjs"


class Fixture(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        data = self.rfile.read(int(self.headers["Content-Length"]))
        if self.path.split("?")[0] != "/v1/responses":
            self.send_error(404)
            return
        marker = self.server.yield_turn("release" if b"Routine response" in data else "reply")
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()

        def emit(kind, **fields):
            data = json.dumps(dict(type=kind, **fields))
            self.wfile.write(f"event: {kind}\ndata: {data}\n\n".encode())

        response = dict(id="resp_1", object="response", status="in_progress", output=[])
        emit("response.created", response=response)
        item = dict(type="message", id="m1", role="assistant", status="in_progress", content=[])
        emit("response.output_item.added", output_index=0, item=item)
        time.sleep(.5)
        item.update(status="completed", content=[dict(type="output_text", text=marker, annotations=[])])
        emit("response.output_item.done", output_index=0, item=item)
        response.update(status="completed", output=[item])
        emit("response.completed", response=response)


def main(root, server):
    port = server.server_port
    env = dict(PATH=root+":"+os.environ["PATH"], HOME=root, XDG_STATE_HOME=root + "/state",
               XDG_CONFIG_HOME=root + "/config", XDG_RUNTIME_DIR=root, XDG_DATA_HOME=root + "/data",
               XDG_CACHE_HOME=root + "/cache", HC_SESSION="test", HC_TEST_ISOLATED="1",
               SHELL="/bin/sh", TERM="xterm-256color", CODEX_HOME=root + "/.codex",
               NO_PROXY="127.0.0.1", HTTP_PROXY="http://127.0.0.1:1", HTTPS_PROXY="http://127.0.0.1:1")

    def cmd(*args, data="", local=env):
        return subprocess.run(args, cwd=root, env=local, input=data, stdout=subprocess.PIPE,
                              text=True, timeout=30, check=True).stdout.strip()

    Path(root, ".codex").mkdir()
    Path(root, ".codex/config.toml").write_text(f"""
model = "fixture"
model_provider = "scripted"
check_for_update_on_startup = false
analytics.enabled = false
sandbox_mode = "read-only"
[model_providers.scripted]
name = "scripted"
base_url = "http://127.0.0.1:{port}/v1"
wire_api = "responses"
[projects.{json.dumps(root)}]
trust_level = "trusted"
""")
    cmd("git", "init", "-q")
    cmd("git", "remote", "add", "origin", "https://github.com/org/demo.git")
    cmd("git", "-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "--allow-empty", "-qm", "seed")
    Path(root, ".cenci").mkdir()
    Path(root, ".cenci/config.json").write_text('{"refinement":{"confirmBeforeApply":false}}')
    gh = Path(root,"gh")
    gh.write_text("""#!/bin/sh
echo '{"number":42,"state":"OPEN","title":"Test","body":"Test","updatedAt":"2026-01-01T00:00:00Z"}'
""")
    gh.chmod(0o700)
    binding = json.loads(cmd("node", route, "bind", "42", "refine"))
    worker = """
import os, subprocess, sys
launch = subprocess.check_output(["node", sys.argv[1], "register", "42", "refine", "codex", "herdr"])
with open("launch","wb") as file:
    file.write(launch)
os.execlp("codex", "codex")
"""
    cmd("herdr-core", "server", "start")
    try:
        address = json.loads(cmd("herdr-core", "run", "--bg", "--json", "--no-parent",
                                 "--name", "cenci-" + binding["run"][:20],
                                 "--", sys.executable, "-c", worker, route))["address"]
        handle = cmd("node", "--input-type=module", "-e", """
            const [module, binding, address] = process.argv.slice(1);
            const { inspect, saveTerminal } = await import(module);
            console.log(saveTerminal(process.cwd(), inspect(JSON.parse(binding), 'refine', address)));
        """, route.with_name("herdr.mjs"), json.dumps(binding), address)
        def wait(state, turn):
            for _ in range(80):
                row = json.loads(cmd("herdr-core", "get", address, "--json"))
                if row["state"] == "finished":
                    assert state == "finished", (state, row.get("exit_code"))
                    return
                if (row.get("status") or {}).get("state") == state and row.get("turn", 0) == turn:
                    return
                time.sleep(.15)
            raise RuntimeError(f"Missing {state} on turn {turn}")

        wait("idle", 0)
        env["CODEX_THREAD_ID"] = "coordinator"
        worker_env = dict(env, CENCI_SANDBOX="1", CENCI_LAUNCH_ID=Path(root,"launch").read_text().strip())

        # A client can issue auxiliary requests for the same input. Only
        # the simulated worker's first request per turn makes a receipt.
        markers = {}
        lock = threading.Lock()
        allow_reply = threading.Event()

        def yield_turn(action):
            if action == "reply" and not allow_reply.wait(timeout=20):
                raise RuntimeError("coordinator missed working state")
            with lock:
                if action not in markers:
                    if action == "reply":
                        cmd("node", route, "pickup", "42", "refine", handle, local=worker_env)
                    markers[action] = cmd("node", route, "yield-refine", "42", handle, action, local=worker_env)
                return markers[action]

        server.yield_turn = yield_turn
        cmd("node", route, "grant-refine", "42", handle, "new")
        cmd("node", route, "send", "42", handle,
            data=f"$cenci:refine 42 --delegated={handle} Apply orchestrate L stories.")
        try:
            wait("working", 0)
            assert json.loads(cmd("node", route, "attention", "42", handle)) == []
            assert json.loads(cmd("node", route, "read", "42", handle)) == {"state": "working"}
        finally:
            allow_reply.set()
        for turn, action in enumerate(("reply", "release"), 1):
            wait("done", turn)
            ready = json.loads(cmd("node", route, "attention", "42", handle))
            assert ready == [dict(id="42", handle=handle, action="question")]
            screen = cmd("node", route, "read", "42", handle)
            assert markers[action] in screen and "› Ask Codex to do anything" in screen
            result = cmd("node", route, action + "-refine", "42", handle, markers[action].split()[1],
                         data="Routine response" if turn == 1 else "")
            assert result == "submitted"
        wait("finished", 2)
        ready = json.loads(cmd("node", route, "attention", "42", handle))
        assert ready == [dict(id="42", handle=handle, action="handoff")]
        print("Verified Codex attention, reply and release without manual focus.")
    finally:
        cmd("herdr-core", "server", "stop")


with tempfile.TemporaryDirectory(prefix="cenci-focus-", dir="/tmp") as root:
    with http.server.ThreadingHTTPServer(("127.0.0.1", 0), Fixture) as server:
        threading.Thread(target=server.serve_forever, daemon=True).start()
        main(root, server)
