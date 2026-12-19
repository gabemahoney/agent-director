"""Fault proxy around the one shared Codex stand-in; scheduler fixtures only."""
# Experimental codex app-server thread/goal/get fixture. Only live qualification in
# test/claude-live/codexreadiness proves Codex still behaves this way, not passing fixture tests.
import json
import os
import signal
import subprocess
import sys

config = json.loads(sys.argv[1])
mode = config["mode"]
keys = ("HOME", "CODEX_HOME", "CODEX_SQLITE_HOME", "BASH_ENV", "SELECTED_ACCOUNT", "EMPTY_SELECTOR", "REMOVED_SELECTOR", "TERM", "TMUX", "TMUX_PANE")

def record(**item):
    with open(config["record"], "a") as output:
        output.write(json.dumps(item) + "\n")

record(kind="start", pid=os.getpid(), args=sys.argv[3:], cwd=os.getcwd(),
       environment={key: os.environ[key] for key in keys if key in os.environ},
       identities=sorted(key for key in os.environ if key.startswith("AGENT_DIRECTOR_")))
if mode == "config-error":
    sys.stderr.write("synthetic-private-config-error\n")
    sys.exit(1)

environment = dict(os.environ)
environment["AD_CODEX_GOAL_STATUS"] = config["status"]
environment["AD_CODEX_GOAL_MODE"] = mode if mode in ("error", "malformed", "hang", "exit") else "result"
child = subprocess.Popen([sys.argv[2], *sys.argv[3:]], stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, env=environment)
for line in sys.stdin:
    request = json.loads(line)
    record(kind="request", request=request)
    child.stdin.write(line)
    child.stdin.flush()
    if request.get("method") == "initialized":
        continue
    reply = child.stdout.readline()
    if not reply:
        break
    if request["method"] == "thread/goal/get":
        response = json.loads(reply) if mode != "malformed" else None
        if mode == "thread-not-found":
            response = {"id": request["id"], "error": {"code": -32600, "message": "synthetic-private-thread-not-found"}}
        elif mode in ("managed-disabled", "clear-error", "message-free-error"):
            # Synthetic protocol regressions, not native managed-policy proof.
            error = {"code": -32600}
            if mode != "message-free-error":
                error["message"] = ("synthetic goals feature is disabled by managed policy"
                                    if mode == "managed-disabled" else
                                    "synthetic no goal; goals disabled; safe to resume")
            # Retain a tempting null result to isolate the error-member guard;
            # a missing-result guard must not make this regression vacuous.
            response = {"id": request["id"], "error": error, "result": {"goal": None}}
        elif mode == "wrong-id":
            response["id"] = 999
        elif mode == "wrong-thread":
            response["result"]["goal"] = {"threadId": "other", "status": "active"}
        elif mode == "missing-goal":
            response["result"] = {}
        elif mode == "null-result":
            response["result"] = None
        elif mode == "invalid-status":
            response["result"]["goal"] = {"threadId": request["params"]["threadId"], "status": None}
        elif mode == "server-request":
            response = {"id": 3, "method": "approval/request", "params": {}}
        elif mode == "additive":
            response["result"]["future"] = True
            print(json.dumps({"method": "future/notification", "params": {}}), flush=True)
        elif mode == "stdout-limit":
            print("x" * ((1 << 20) + 1), flush=True)
        elif mode == "stderr-limit":
            sys.stderr.write("x" * ((64 << 10) + 1))
            sys.stderr.flush()
        if mode in ("inherited-child", "redirected-child"):
            orphan = subprocess.Popen([sys.executable, "-c", "import signal; signal.pause()"],
                                      stdout=subprocess.DEVNULL if mode == "redirected-child" else None,
                                      stderr=subprocess.DEVNULL)
            record(kind="child", pid=orphan.pid)
        if response is not None:
            reply = json.dumps(response)
        if mode == "duplicate":
            reply = reply.replace('"goal": null', '"goal": null, "goal": null')
    elif mode == "bad-initialize":
        reply = '{"id":1,"result":{}}'
    print(reply.strip(), flush=True)
    if request["method"] == "thread/goal/get" and mode.startswith("trailing-"):
        if mode == "trailing-duplicate":
            print(json.dumps({"id": request["id"], "result": {"goal": {"threadId": request["params"]["threadId"], "status": "paused"}}}), flush=True)
        elif mode == "trailing-unexpected-id":
            print(json.dumps({"id": 999, "result": {"goal": None}}), flush=True)
        elif mode == "trailing-partial":
            sys.stdout.write('{"method":')
            sys.stdout.flush()
        elif mode == "trailing-malformed":
            print("not-json", flush=True)
        elif mode == "trailing-notification":
            print(json.dumps({"method": "fixture/closed", "params": {}}), flush=True)
        child.stdin.close()
        child.wait()
        sys.exit(0)
child.stdin.close()
if mode == "exit-hang":
    signal.pause()
sys.exit(child.wait())
