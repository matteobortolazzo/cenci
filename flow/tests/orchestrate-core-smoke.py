"""Opt-in real Herdr Core with a synthetic OSC reporter. No agent or account."""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import time

scripts = Path(__file__).resolve().parents[1] / "skills/orchestrate/scripts"
route = scripts / "route.mjs"


def main(root):
    env = dict(PATH=os.environ["PATH"], HOME=root, XDG_STATE_HOME=root + "/state",
               XDG_CONFIG_HOME=root + "/config", XDG_RUNTIME_DIR=root, XDG_DATA_HOME=root + "/data",
               XDG_CACHE_HOME=root + "/cache", HC_SESSION="test", HC_TEST_ISOLATED="1",
               SHELL="/bin/sh", TERM="xterm-256color")

    def hc(*args, check=True):
        return subprocess.run(["herdr-core", *args], env=env, cwd=root, text=True,
                              capture_output=True, timeout=25, check=check)

    def run(*args, data=""):
        result = subprocess.run(args, cwd=root, env=env, text=True, input=data, capture_output=True,
                                timeout=20)
        if result.returncode:
            print("command failed", result.returncode, result.stderr[:200])
            result.check_returncode()
        return result.stdout.strip()

    def call(*args, data=""):
        return run("node", route, *args, data=data)

    print(hc("--version").stdout.strip())
    run("git", "init", "-q")
    run("git", "remote", "add", "origin", "https://github.com/org/demo.git")
    binding = json.loads(call("bind", "42", "implement"))
    hc("server", "start")
    try:
        reporter = r'''
import json, os, subprocess, sys, time, tty
route, hook, signal = sys.argv[1:]
launch = subprocess.check_output(["node", route, "register", "42", "implement", "claude", "herdr"],
                                 text=True).strip()
print("\x1b]7501;state=working:app=claude-code\x07", flush=True)
while not os.path.exists(signal):
    time.sleep(.05)
time.sleep(.8)
message = "CENCI-QUESTION\n1. Which test? Integration or unit"
print(message + "\n❯ \x1b]7501;state=done:app=claude-code\x07", flush=True)
event = dict(hook_event_name="Stop", session_id="isolated", last_assistant_message=message)
result = subprocess.run(["node", hook], text=True, input=json.dumps(event), capture_output=True,
                        env=dict(os.environ, CENCI_SANDBOX="1", CENCI_LAUNCH_ID=launch))
if result.returncode == 2 and "1. Integration." in result.stderr:
    print("\x1b]7501;state=working:app=claude-code\x07", flush=True)
    event["last_assistant_message"] = "Completed"
    subprocess.run(["node", hook], text=True, input=json.dumps(event), capture_output=True, check=True,
                   env=dict(os.environ, CENCI_SANDBOX="1", CENCI_LAUNCH_ID=launch))
    tty.setraw(0)
    print("\x1b[?1004h\r\nHook delivered the coordinator reply\r\n❯ \x1b]7501;state=done:app=claude-code\x07", flush=True)
    if os.read(0, 100) == b"\x1b[I":
        print("\x1b]7501;state=idle:app=claude-code\x07", flush=True)
time.sleep(30)
'''
        signal = Path(root) / "ask"
        address = json.loads(hc("run", "--bg", "--json", "--no-parent", "--name", "cenci-" + binding["run"][:20],
                                "--", sys.executable, "-c", reporter, str(route), str(scripts / "question-hook.mjs"),
                                str(signal)).stdout)["address"]
        handle = run("node", "--input-type=module", "-e", """
            const [module, binding, address] = process.argv.slice(1);
            const { inspect, saveTerminal } = await import(module);
            console.log(saveTerminal(process.cwd(), inspect(JSON.parse(binding), 'implement', address)));
        """, str(scripts / "herdr.mjs"), json.dumps(binding), address)
        assert call("inspect", "42", handle) == address
        for _ in range(60):
            status = json.loads(hc("get", address, "--json").stdout).get("status") or {}
            if status.get("state") == "working":
                break
            time.sleep(.1)
        else:
            raise RuntimeError("missing working")
        assert json.loads(call("read", "42", handle)) == {"state": "working"}
        assert json.loads(call("attention", "--wait", "1", "42", handle)) == []
        signal.touch()
        started = time.monotonic()
        ready = json.loads(call("attention", "--wait", "8", "42", handle))
        assert ready == [dict(id="42", handle=handle, action="question")]
        assert time.monotonic() - started < 7, "question detected only at timeout"
        print("Verified quiet wait and early wake on a worker question.")
        for args in ((), ("--lines", "20"), ("--json",)):
            read = hc("read", address, *args, check=False)
            print("read", args, read.returncode, read.stdout.strip()[:400])
        result = hc("send", "--if", "idle", "--", address, "Use integration.", check=False)
        print("send --if idle", result.returncode, result.stdout, result.stderr)
        assert result.returncode == 10 and "status_mismatch" in result.stderr
        for _ in range(20):
            request = json.loads(call("question", "42", handle))
            if request:
                assert request["turn"] == 1
                assert call("answer", "42", handle, request["token"], data="1. Integration.") == "queued"
                break
            time.sleep(.1)
        for _ in range(20):
            screen = call("read", "42", handle)
            if "Hook delivered the coordinator reply" in screen:
                print("Verified the implementation reply through the Stop hook.")
                break
            time.sleep(.1)
        else:
            raise RuntimeError("missing hook delivery")

        try:
            assert call("focus", "42", handle) == "idle"
        finally:
            after = json.loads(hc("get", address, "--json").stdout)
            print("after viewer", after.get("turn"), (after.get("status") or {}).get("state"))
        print("Verified viewer focus and reporter transition to idle.")
    finally:
        hc("server", "stop")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="cenci-hc-", dir="/tmp") as directory:
        main(directory)
