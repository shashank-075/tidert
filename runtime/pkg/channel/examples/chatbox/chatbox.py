"""An example TideRT channel with no SDK: JSON-RPC 2.0 on stdin and stdout, one message per line."""

import base64
import hmac
import json
import sys
import threading
import urllib.error
import urllib.request
from datetime import datetime, timezone

METHOD_NOT_FOUND = -32601
INVALID_PARAMS = -32602
INTERNAL = -32603
CONFIG = -32001
PLATFORM = -32002
UNSUPPORTED = -32003

accounts = {}
write_lock = threading.Lock()


class ChannelError(Exception):
    def __init__(self, code, message, retryable=False):
        super().__init__(message)
        self.code, self.retryable = code, retryable


def initialize(params):
    return {
        "name": "chatbox",
        "version": "1.0.0",
        "protocol": "1",
        "capabilities": {"text": {"max_length": 1000}, "inbound": ["text"]},
    }


def instance_open(params):
    config, secrets = params.get("config") or {}, params.get("secrets") or {}
    if not config.get("api_base") or not secrets.get("webhook_token"):
        raise ChannelError(CONFIG, "api_base and webhook_token are required")
    accounts[params["id"]] = {"api": config["api_base"].rstrip("/"), "token": secrets["webhook_token"]}
    return {}


def instance_close(params):
    accounts.pop(params["instance"], None)
    return {}


def account(params):
    if params["instance"] not in accounts:
        raise ChannelError(INVALID_PARAMS, "this instance is not open")
    return accounts[params["instance"]]


def webhook(params):
    expected = account(params)["token"]
    given = (params.get("headers") or {}).get("X-Chatbox-Token", [""])[0]
    if not hmac.compare_digest(given.encode(), expected.encode()):
        return {"status": 401}
    try:
        post = json.loads(base64.b64decode(params.get("body") or ""))
        event = {
            "id": post["message_id"],
            "type": "message",
            "at": datetime.now(timezone.utc).isoformat(),
            "sender": {"id": post["user"]},
            "chat": {"id": post["user"], "kind": "private"},
            "parts": [{"type": "text", "text": post["body"]}],
        }
    except (ValueError, KeyError, TypeError):
        return {"status": 400}
    return {"status": 200, "events": [event]}


def send(params):
    message = params["message"]
    if message["type"] != "text":
        raise ChannelError(UNSUPPORTED, "this channel only sends text")
    request = urllib.request.Request(
        account(params)["api"] + "/messages",
        data=json.dumps({"to": params["target"]["chat_id"], "text": message["text"]}).encode(),
        headers={"Content-Type": "application/json", "Idempotency-Key": params["idempotency_key"]},
    )
    try:
        with urllib.request.urlopen(request, timeout=30) as response:
            return {"message_id": str(json.load(response).get("id", ""))}
    except urllib.error.HTTPError as error:
        retryable = error.code == 429 or error.code >= 500
        raise ChannelError(PLATFORM, f"the platform answered {error.code}", retryable)
    except OSError as error:
        raise ChannelError(PLATFORM, f"the platform did not answer: {error}", retryable=True)


METHODS = {
    "initialize": initialize,
    "instance.open": instance_open,
    "instance.close": instance_close,
    "webhook": webhook,
    "send": send,
    "health": lambda params: {},
    "shutdown": lambda params: {},
}


def answer(request):
    reply = {"jsonrpc": "2.0", "id": request.get("id")}
    try:
        method = METHODS.get(request["method"])
        if method is None:
            raise ChannelError(METHOD_NOT_FOUND, "unknown method " + request["method"])
        reply["result"] = method(request.get("params") or {})
    except ChannelError as error:
        reply["error"] = {"code": error.code, "message": str(error), "data": {"retryable": error.retryable}}
    except Exception as error:
        # stderr goes to the runtime's log; stdout belongs to the protocol.
        print(f"{request.get('method')}: {error!r}", file=sys.stderr, flush=True)
        reply["error"] = {"code": INTERNAL, "message": "internal error"}
    if reply["id"] is not None:
        with write_lock:
            sys.stdout.write(json.dumps(reply) + "\n")
            sys.stdout.flush()


for line in sys.stdin:
    if not line.strip():
        continue
    request = json.loads(line)
    # A slow send to one person must not hold back the others.
    worker = threading.Thread(target=answer, args=(request,), daemon=True)
    worker.start()
    if request.get("method") == "shutdown":
        worker.join()
        break
