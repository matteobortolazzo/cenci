"""Opt-in Claude Code Stop/asyncRewake probe in a private Herdr Core.

The model is an offline loopback fixture. Claude has no tools and the
launch is registered without starting a container. Only the authorized
release uses the terminal, after verifying the second turn and handoff.
"""
import http.server
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import threading
import time

flow = Path(__file__).resolve().parents[1]
route = flow / "skills/orchestrate/scripts/route.mjs"
request = "CENCI-QUESTION\n1. Which tests should I use?"
response = "1. Use integration tests for this change."
received = threading.Event()


class Fixture(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        if self.path.split("?")[0] != "/v1/messages":
            self.send_error(404)
            return
        data = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        messages = json.dumps(data["messages"])
        if "Routine coordinator reply only." in messages and response in messages:
            received.set()
        text = "Reply received.\nCENCI-RELEASE" if received.is_set() else request
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()

        def emit(kind, **fields):
            event = json.dumps(dict(type=kind, **fields))
            self.wfile.write(f"event: {kind}\ndata: {event}\n\n".encode())

        emit("message_start", message=dict(id="msg_fixture", type="message", role="assistant",
             model=data["model"], content=[], stop_reason=None, stop_sequence=None,
             usage=dict(input_tokens=1, output_tokens=1)))
        emit("content_block_start", index=0, content_block=dict(type="text", text=""))
        emit("content_block_delta", index=0, delta=dict(type="text_delta", text=text))
        emit("content_block_stop", index=0)
        emit("message_delta", delta=dict(stop_reason="end_turn", stop_sequence=None),
             usage=dict(output_tokens=5))
        emit("message_stop")


def run(root, port):
    env = dict(PATH=root + os.pathsep + os.environ["PATH"], HOME=root, XDG_STATE_HOME=root + "/state",
               XDG_CONFIG_HOME=root + "/config", XDG_RUNTIME_DIR=root, XDG_DATA_HOME=root + "/data",
               XDG_CACHE_HOME=root + "/cache", HC_SESSION="test", HC_TEST_ISOLATED="1",
               SHELL="/bin/sh", TERM="xterm-256color",
               ANTHROPIC_BASE_URL=f"http://127.0.0.1:{port}", ANTHROPIC_AUTH_TOKEN="fixture",
               DISABLE_AUTOUPDATER="1", CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC="1", NO_PROXY="127.0.0.1",
               HTTP_PROXY="http://127.0.0.1:1", HTTPS_PROXY="http://127.0.0.1:1")
    env["CODEX_THREAD_ID"] = "fixture-coordinator"
    gh = Path(root, "gh")
    gh.write_text("""#!/bin/sh
case "$1" in
    pr) echo '[]' ;;
    api) echo '[{"number":42,"milestone":{"number":28},"state":"open","labels":[{"name":"Refined"}]}]' ;;
    *) exit 2 ;;
esac
""")
    gh.chmod(0o700)

    def cmd(*args, data=""):
        return subprocess.run(args, cwd=root, env=env, input=data, capture_output=True,
                              text=True, timeout=30, check=True).stdout.strip()

    def cli(*args, data=""):
        return cmd("node", route, *args, data=data)

    Path(root, ".claude.json").write_text(json.dumps(dict(hasCompletedOnboarding=True,
        projects={root: dict(hasTrustDialogAccepted=True)}, theme="dark")))
    Path(root, ".claude").mkdir()
    Path(root, ".claude/settings.json").write_text(json.dumps(dict(
        tui="fullscreen", statusLine=dict(type="command", command="printf 'Fixture | main | 1%% context'"))))
    cmd("git", "init", "-q")
    cmd("git", "remote", "add", "origin", "https://github.com/org/demo.git")
    binding = json.loads(cli("bind", "42", "implement"))
    worker = """
import os, subprocess, sys
route, flow = sys.argv[1:]
launch = subprocess.check_output(["node", route, "register", "42", "implement", "claude", "herdr"],
                                 text=True).strip()
os.environ.update(CENCI_SANDBOX="1", CENCI_LAUNCH_ID=launch)
os.execlp("claude", "claude", "--plugin-dir", flow, "--strict-mcp-config", "--tools", "",
          "--permission-mode", "default", "--prompt-suggestions", "off",
          "--", "Ask the fixture question.")
"""
    cmd("herdr-core", "server", "start")
    try:
        address = json.loads(cmd("herdr-core", "run", "--bg", "--json", "--no-parent",
                                 "--name", "cenci-" + binding["run"][:20],
                                 "--", sys.executable, "-c", worker, route, flow))["address"]
        handle = cmd("node", "--input-type=module", "-e", """
            const [module, binding, address] = process.argv.slice(1);
            const { inspect, saveTerminal } = await import(module);
            console.log(saveTerminal(process.cwd(), inspect(JSON.parse(binding), 'implement', address)));
        """, route.with_name("herdr.mjs"), json.dumps(binding), address)
        for _ in range(60):
            row = json.loads(cmd("herdr-core", "get", address, "--json"))
            if (row.get("status") or {}).get("state") == "done":
                pending = json.loads(cli("question", "42", handle) or "null")
                if pending:
                    cli("milestone", "start", "28", "pull")
                    cli("milestone", "set", "28", "42", "implement", data='["file"]')
                    assert json.loads(cli("milestone", "recover", "28", "42"))["handle"] == handle
                    status = json.loads(cli("milestone", "next", "28"))
                    assert status["open"] == status["writers"] == 1
                    assert status["attention"][0]["action"] == "question"
                    assert pending["question"] == request.split("\n")[1]
                    assert cli("answer", "42", handle, pending["token"], data=response) == "queued"
                    if received.wait(20):
                        print("Claude resumed after done with the exact coordinator reply.")
                        released = False
                        for _ in range(48):
                            time.sleep(.25)
                            row = json.loads(cmd("herdr-core", "get", address, "--json"))
                            if (not released and row.get("turn") == 2 and
                                    (row.get("status") or {}).get("state") == "done"):
                                time.sleep(1)
                                assert cli("release", "42", handle) == "submitted"
                                released = True
                            if row["state"] == "finished":
                                assert released
                                assert cli("finished", "42", handle) == "finished"
                                status = json.loads(cli("milestone", "next", "28"))
                                assert status["open"] == 0 and status["attention"][0]["action"] == "handoff"
                                print("Claude exited through the verified handoff.")
                                return
                    break
            time.sleep(.25)
        print(row.get("state"), (row.get("status") or {}).get("state"), row.get("turn"))
        raise AssertionError("Could not verify reply and release")
    finally:
        cmd("herdr-core", "server", "stop")


with tempfile.TemporaryDirectory(prefix="cenci-claude-hc-", dir="/tmp") as tmp:
    with http.server.ThreadingHTTPServer(("127.0.0.1", 0), Fixture) as server:
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            run(tmp, server.server_port)
        finally:
            server.shutdown()
            thread.join()
