"""Opt-in Claude Code argv and pickup smoke.

Run CENCI_TEST_CLAUDE_CLIENT=1 bash flow/tests/orchestrate-herdr.test.sh.
The installed client and checkout plugin are real. Core, container, ticket
and model responses are local fixtures. There is no live model or GitHub.
"""
import http.server
import json
import os
import shlex
import shutil
import subprocess
import threading


def check(route, home, launch):
    prompt = (home / "initial").read_text()
    pin = prompt.split("--invocation=")[1]
    command = shlex.join(["node", str(route), "pickup", "43", "implement", pin])
    expanded = threading.Event()
    consumed = threading.Event()

    class Model(http.server.BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def do_POST(self):
            if self.path.split("?")[0] != "/v1/messages":
                self.send_error(404)
                return
            data = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            messages = json.dumps(data["messages"])
            tool = False
            if "Coordinated Claude invocation" in messages and pin in messages and not expanded.is_set():
                expanded.set()
                tool = True
            elif expanded.is_set() and "tool_result" in messages and "Apply orchestrate L stories." in messages and "Scope Scope" in messages:
                consumed.set()

            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.end_headers()

            def emit(kind, **fields):
                event = json.dumps(dict(type=kind, **fields))
                self.wfile.write(f"event: {kind}\ndata: {event}\n\n".encode())

            emit("message_start", message=dict(id="msg_cenci", type="message", role="assistant",
                 model=data["model"], content=[], stop_reason=None, stop_sequence=None,
                 usage=dict(input_tokens=1, output_tokens=1)))
            if tool:
                block = dict(type="tool_use", id="toolu_cenci", name="Bash", input={})
                delta = dict(type="input_json_delta", partial_json=json.dumps(dict(command=command)))
            else:
                block = dict(type="text", text="")
                delta = dict(type="text_delta", text="Fixture complete")
            emit("content_block_start", index=0, content_block=block)
            emit("content_block_delta", index=0, delta=delta)
            emit("content_block_stop", index=0)
            emit("message_delta", delta=dict(stop_reason="tool_use" if tool else "end_turn",
                 stop_sequence=None), usage=dict(output_tokens=5))
            emit("message_stop")

    # Allowlist the child environment. All model traffic goes to this
    # process. Unrelated HTTP endpoints get a closed local proxy.
    with http.server.ThreadingHTTPServer(("127.0.0.1", 0), Model) as server:
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        env = dict(HOME=str(home), PATH=os.environ["PATH"], CENCI_LAUNCH_ID=launch, CENCI_SANDBOX="1",
                   ANTHROPIC_BASE_URL=f"http://127.0.0.1:{server.server_port}",
                   ANTHROPIC_API_KEY="sk-ant-cenci-offline-smoke", DISABLE_AUTOUPDATER="1",
                   CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC="1", NO_PROXY="127.0.0.1",
                   HTTP_PROXY="http://127.0.0.1:1", HTTPS_PROXY="http://127.0.0.1:1")
        try:
            client = subprocess.run([shutil.which("claude"), "--plugin-dir", str(route.parents[3]),
                                     "--strict-mcp-config", "--no-session-persistence", "--tools", "Bash",
                                     "--allowedTools", "Bash(" + command + ")", "--permission-mode", "dontAsk",
                                     "--print", "--prompt-suggestions", "off", "--", prompt],
                                    cwd=home, env=env, stdin=subprocess.DEVNULL,
                                    capture_output=True, timeout=40)
        finally:
            server.shutdown()
            thread.join()
    if client.returncode or not expanded.is_set() or not consumed.is_set():
        raise AssertionError(f"Claude exited {client.returncode}, skill expanded {expanded.is_set()}, "
                             f"pickup consumed {consumed.is_set()}")
