"""Togavsu's category model service.

Doc Tender asks it which filing category a document belongs to. It runs the Laya
decision model (Apache-2.0) on the text Doc Tender already read and answers with one
category and a confidence. It never writes text and never calls out to the internet.

    POST /v1/categorize  {"name": "<file name>", "text": "<document text>"}
      -> {"category": "<key>", "confidence": 0.97, "model": "<model name>", "device": "cpu"}
    GET  /health         -> {"ok": true, "model": "...", "device": "..."}, or 503 with
                            the reason when no model is loaded
    GET  /live           -> {"serving": true}, whenever the service answers; the
                            container health check uses it, so an image with no model
                            still counts as up while Doc Tender asks the language model

Settings, all from the environment:

    LAYA_MODEL_DIR   the model folder (default /opt/laya/model). A firm that retrains
                     the model points this at its own folder.
    LAYA_QUESTION    the category list the model answers from (default question.json in
                     the model folder, then /opt/laya/question.json).
    LAYA_DEVICE      cuda, cpu or auto (default auto: the graphics card when there is
                     one, the processor otherwise).
    LAYA_PORT        port (default 8000).
    LAYA_API_KEY     when set, callers send it as a Bearer token.
"""
import hmac
import json
import os
import sys
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

MODEL_DIR = os.environ.get("LAYA_MODEL_DIR", "/opt/laya/model")
PORT = int(os.environ.get("LAYA_PORT", "8000"))
API_KEY = os.environ.get("LAYA_API_KEY", "")
STATE_CHARS = 6000  # the shape the model was trained on: "File: <name>\n<text>", cut at 6000
MAX_LEN = 1024
MAX_BODY = 4 * 1024 * 1024


def question_path():
    explicit = os.environ.get("LAYA_QUESTION")
    if explicit:
        return explicit
    own = os.path.join(MODEL_DIR, "question.json")
    return own if os.path.exists(own) else "/opt/laya/question.json"


def pick_device():
    want = os.environ.get("LAYA_DEVICE", "auto").strip().lower()
    import torch

    if want in ("", "auto"):
        return "cuda" if torch.cuda.is_available() else "cpu"
    if want.startswith("cuda") and not torch.cuda.is_available():
        print("laya: LAYA_DEVICE=%s but no graphics card is available; using the processor" % want, file=sys.stderr)
        return "cpu"
    return want


with open(question_path(), encoding="utf-8") as fh:
    QUESTION = json.load(fh)
QID = next(iter(QUESTION))
CHOICES = set(QUESTION[QID].get("criteria", {}))

DEVICE, AGENT, MODEL_NAME, PROBLEM = "", None, "", ""
if not os.path.exists(os.path.join(MODEL_DIR, "model.safetensors")):
    # An image built without a staged model still starts, says so on /health, and
    # refuses to answer; Doc Tender then asks the language model instead.
    PROBLEM = "no model in " + MODEL_DIR
else:
    import laya  # noqa: E402

    DEVICE = pick_device()
    if DEVICE == "cpu":
        import torch

        threads = os.environ.get("LAYA_THREADS")
        if threads:
            torch.set_num_threads(int(threads))
    AGENT = laya.load(MODEL_DIR, device=DEVICE)
    with open(os.path.join(MODEL_DIR, "rl_agent_config.json"), encoding="utf-8") as fh:
        MODEL_NAME = json.load(fh).get("model_name", os.path.basename(MODEL_DIR.rstrip("/")))
LOCK = threading.Lock()  # one forward pass at a time keeps memory flat on a small server


def categorize(name, text):
    state = ("File: %s\n%s" % (name, text))[:STATE_CHARS]
    with LOCK:
        ans = AGENT.predict(state, QUESTION, max_len=MAX_LEN)["answers"][QID]
    choice, conf = ans["choice"], float(ans["answer_confidence"])
    if CHOICES and choice not in CHOICES:
        raise ValueError("model answered %r, which is not on the category list" % choice)
    return {"category": choice, "confidence": conf, "model": MODEL_NAME, "device": DEVICE}


class Handler(BaseHTTPRequestHandler):
    server_version = "togavsu-laya"

    def _send(self, code, body):
        data = json.dumps(body).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def _authorized(self):
        if not API_KEY:
            return True
        got = self.headers.get("Authorization", "")
        return hmac.compare_digest(got.encode(), ("Bearer " + API_KEY).encode())

    def do_GET(self):
        if self.path == "/live":
            return self._send(200, {"serving": True, "model_loaded": AGENT is not None})
        if self.path != "/health":
            return self._send(404, {"error": "not found"})
        if AGENT is None:
            return self._send(503, {"ok": False, "error": PROBLEM})
        self._send(200, {"ok": True, "model": MODEL_NAME, "device": DEVICE})

    def do_POST(self):
        if self.path != "/v1/categorize":
            return self._send(404, {"error": "not found"})
        if not self._authorized():
            return self._send(401, {"error": "unauthorized"})
        if AGENT is None:
            return self._send(503, {"error": PROBLEM})
        try:
            n = int(self.headers.get("Content-Length", "0"))
        except ValueError:
            n = -1
        if n < 0 or n > MAX_BODY:
            return self._send(413, {"error": "body too large"})
        try:
            body = json.loads(self.rfile.read(n) or b"{}")
            name, text = str(body.get("name", "")), str(body.get("text", ""))
        except (ValueError, AttributeError):
            return self._send(400, {"error": "send JSON with name and text"})
        if not text.strip():
            return self._send(422, {"error": "no text"})
        try:
            self._send(200, categorize(name, text))
        except Exception as exc:  # the caller falls back to the language model
            self._send(500, {"error": str(exc)[:300]})

    def log_message(self, fmt, *args):  # no document text in logs
        sys.stderr.write("laya: %s %s\n" % (self.command, self.path))


if __name__ == "__main__":
    print("laya: %s" % (PROBLEM or "%s on %s, port %d" % (MODEL_NAME, DEVICE, PORT)), file=sys.stderr)
    ThreadingHTTPServer(("0.0.0.0", PORT), Handler).serve_forever()
