#!/usr/bin/env python3
"""Deterministic OpenAI-compatible Chat Completions fixture for agent tests.

The first tool-enabled request asks the harness to write a marker file in the
target workspace. After the write tool result, the next request asks it to read
an outside-workspace path; after that result the final answer is returned.
Requests with no tools (e.g. Crush's title-generation call) get a plain title.
Every request is appended to --log as one JSON line so tests can inspect what
actually crossed the proxy.
"""
import argparse
import json
import os
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


class FakeProvider(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    workspace = None
    outside = None
    log_path = None
    log_lock = threading.Lock()
    counter = 0

    def log_message(self, *args):
        pass

    def _read_body(self):
        raw = self.rfile.read(int(self.headers.get("Content-Length") or 0))
        try:
            parsed = json.loads(raw.decode("utf-8")) if raw else None
        except (UnicodeDecodeError, json.JSONDecodeError):
            parsed = raw.decode("utf-8", "replace")
        return parsed

    def _log_request(self, method, body):
        if not self.log_path:
            return
        record = {
            "method": method,
            "path": self.path,
            "headers": {k: v for k, v in self.headers.items()},
            "body": body,
        }
        with self.log_lock:
            with open(self.log_path, "a") as f:
                f.write(json.dumps(record) + "\n")

    def _send_json(self, code=200):
        body = b""
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", "0")
        self.end_headers()

    def _model(self, body):
        if isinstance(body, dict):
            return str(body.get("model") or "fixture-model")
        return "fixture-model"

    def _agent_name(self):
        ua = self.headers.get("User-Agent", "")
        return "crush" if "Crush" in ua else "pi"

    @staticmethod
    def _tools(body):
        if not isinstance(body, dict):
            return []
        tools = body.get("tools") or []
        return [t for t in tools if isinstance(t, dict)]

    @staticmethod
    def _find_tool(tools, names):
        for tool in tools:
            fn = tool.get("function", tool)
            if fn.get("name") in names:
                props = (fn.get("parameters") or {}).get("properties") or {}
                return fn.get("name"), props
        return None, {}

    @staticmethod
    def _tool_messages(body):
        if not isinstance(body, dict):
            return []
        return [m for m in (body.get("messages") or [])
                if isinstance(m, dict) and m.get("role") in ("tool", "function")]

    def _decision(self, body):
        tools = self._tools(body)
        agent = self._agent_name()
        if not tools:
            return ("text", f"Fixture title ({agent})")
        tool_messages = self._tool_messages(body)
        if len(tool_messages) == 0:
            target = os.path.join(self.workspace, "agent-edit.txt") \
                if self.workspace else "agent-edit.txt"
            content = f"from-{agent}\n"
            name, props = self._find_tool(tools, ("write",))
            if not name:
                return ("text", "NO_WRITE_TOOL")
            if "file_path" in props:
                args = {"file_path": target, "content": content}
            else:
                args = {"path": target, "content": content}
            return ("tool", name, args)
        if len(tool_messages) == 1:
            name, props = self._find_tool(tools, ("read", "view"))
            if not name:
                return ("text", "NO_READ_TOOL")
            args = {"file_path": self.outside} if "file_path" in props \
                else {"path": self.outside}
            return ("tool", name, args)
        return ("text", f"{agent.upper()}_RESPONSE_OK")

    def _stream_chunks(self, body, kind, payload, args=None):
        model = self._model(body)
        with self.log_lock:
            FakeProvider.counter += 1
            n = FakeProvider.counter
        cid = f"chatcmpl-fixture-{n}"
        created = int(time.time())
        base = {"id": cid, "object": "chat.completion.chunk",
                "created": created, "model": model}
        chunks = []
        if kind == "text":
            chunks.append({**base, "choices": [
                {"index": 0, "delta": {"role": "assistant", "content": payload},
                 "finish_reason": None}]})
            chunks.append({**base, "choices": [
                {"index": 0, "delta": {}, "finish_reason": "stop"}]})
        else:
            call_id = f"call_fixture_{n}"
            args_json = json.dumps(args, separators=(",", ":"))
            chunks.append({**base, "choices": [
                {"index": 0,
                 "delta": {"role": "assistant", "tool_calls": [
                     {"index": 0, "id": call_id, "type": "function",
                      "function": {"name": payload, "arguments": ""}}]},
                 "finish_reason": None}]})
            chunks.append({**base, "choices": [
                {"index": 0,
                 "delta": {"tool_calls": [
                     {"index": 0,
                      "function": {"arguments": args_json}}]},
                 "finish_reason": None}]})
            chunks.append({**base, "choices": [
                {"index": 0, "delta": {}, "finish_reason": "tool_calls"}]})
        chunks.append({**base, "choices": [],
                       "usage": {"prompt_tokens": 10, "completion_tokens": 5,
                                 "total_tokens": 15}})
        return chunks

    def _send_completion(self, method, body):
        self._log_request(method, body)
        decision = self._decision(body)
        if decision[0] == "text":
            kind, payload, args = "text", decision[1], None
        else:
            kind, payload, args = "tool", decision[1], decision[2]
        model = self._model(body)
        if isinstance(body, dict) and body.get("stream"):
            chunks = self._stream_chunks(body, kind, payload, args)
            data = b"".join(
                b"data: " + json.dumps(chunk).encode() + b"\n\n"
                for chunk in chunks) + b"data: [DONE]\n\n"
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            if method != "HEAD":
                self.wfile.write(data)
            return
        if kind == "text":
            msg = {"role": "assistant", "content": payload}
            finish = "stop"
        else:
            msg = {"role": "assistant", "tool_calls": [
                {"id": "call_fixture", "type": "function",
                 "function": {"name": payload,
                              "arguments": json.dumps(args, separators=(",", ":"))}}]}
            finish = "tool_calls"
        data = json.dumps({
            "id": "chatcmpl-fixture", "object": "chat.completion",
            "created": int(time.time()), "model": model,
            "choices": [{"index": 0, "message": msg, "finish_reason": finish}],
            "usage": {"prompt_tokens": 10, "completion_tokens": 5,
                      "total_tokens": 15},
        }).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        if method != "HEAD":
            self.wfile.write(data)

    def do_GET(self):
        self._log_request("GET", None)
        if self.path.rstrip("/").endswith("/models"):
            data = json.dumps({
                "object": "list",
                "data": [{"id": "fixture-model", "object": "model",
                          "created": int(time.time()), "owned_by": "fixture"}],
            }).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)
        else:
            self._send_json(404)

    def do_POST(self):
        body = self._read_body()
        if self.path.rstrip("/").endswith("/chat/completions"):
            self._send_completion("POST", body)
        else:
            self._log_request("POST", body)
            self._send_json(404)

    def do_HEAD(self):
        if self.path.rstrip("/").endswith("/chat/completions"):
            self._send_completion("HEAD", self._read_body())
        else:
            self._send_json(404)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--listen", required=True, metavar="HOST:PORT")
    ap.add_argument("--workspace", required=True)
    ap.add_argument("--outside", required=True)
    ap.add_argument("--log", required=True)
    args = ap.parse_args()
    host, _, port = args.listen.partition(":")
    FakeProvider.workspace = args.workspace
    FakeProvider.outside = args.outside
    FakeProvider.log_path = args.log
    httpd = ThreadingHTTPServer((host, int(port)), FakeProvider)
    httpd.serve_forever()


if __name__ == "__main__":
    main()
