#!/usr/bin/env python3
"""credproxy — the hurdbox host-side credential + policy proxy.

Sits between a sandbox (or the motherhurd) and the network. All egress the sandbox
is given goes through here. Responsibilities (PLAN.md phase 2):

  * forward proxying: CONNECT tunnels (policy-checked, byte-for-byte) and plain
    HTTP absolute-form proxy requests (rewritten, forwarded, scrubbed)
  * credential injection: LLM provider keys live only in the host config
    (~/.config/hurdbox/secrets, "host=secret" lines); requests to a host with a
    secret get `Authorization: Bearer <secret>` and any client-supplied auth
    headers are stripped, so the real key never enters a sandbox
  * origin-form routing: a request to the proxy itself with path /HOST/REST is
    forwarded to https://HOST/REST (scheme overridable) — this is how agents use
    it via `*_BASE_URL=http://<proxy>/api.anthropic.com` without any MITM CA
  * response scrubbing: secret values are redacted from proxied bodies, so an
    allowlisted host cannot echo a key back into the sandbox
  * audit log: one line per request on stdout

Stdlib only. Threading: one thread per client connection, two more per tunnel.

shortcut: responses are buffered whole (chunked/SSE streams included) so bodies
can be scrubbed and re-sent with a fixed content-length; live streaming latency is
lost, fine for v0.1, revisit when an agent needs token-at-a-time streaming.
"""

import argparse
import fnmatch
import http.client
import os
import re
import socket
import ssl
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

REDACTED = b"[REDACTED]"

# Headers we drop from client requests (credentials must come only from us).
STRIP_REQUEST_HEADERS = {
    "authorization", "proxy-authorization",
    "x-api-key", "x-goog-api-key", "api-key",
}
# Hop-by-hop headers we never forward either way.
HOP_BY_HOP = {
    "connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
    "te", "trailer", "transfer-encoding", "upgrade", "proxy-connection",
    "content-length",
}
# Bodies of these content types get scrubbed; everything else passes untouched.
SCRUB_TYPES = ("text/", "application/json", "application/xml",
               "application/javascript", "application/x-wwwjson")

# Named allowlist bundles. The default posture mirrors Docker Sandbox's
# default-ai-services list; package/code bundles are opt-in via "bundle NAME"
# lines in the policy file.
ALLOW_BUNDLES = {
    "default-ai-services": (
        "**.chatgpt.com",
        "**.oaistatic.com",
        "**.oaiusercontent.com",
        "**.openai.com",
        "api.anthropic.com",
        "api.perplexity.ai",
        "cdn.openaimerge.com",
        "chatgpt.com",
        "gemini.google.com",
        "generativelanguage.googleapis.com",
        "models.dev",
        "nanoclaw.dev",
        "platform.claude.com",
        "play.googleapis.com",
        "statsig.anthropic.com",
    ),
    "package-managers": (
        "pypi.org", "files.pythonhosted.org",
        "registry.npmjs.org", "proxy.golang.org",
        "crates.io", "static.crates.io",
    ),
    "code-hosts": (
        "github.com", "codeload.github.com",
        "objects.githubusercontent.com", "raw.githubusercontent.com",
    ),
}

PRESETS = {
    "allow-all": {"default": True, "bundles": ()},
    "default-allowlist": {"default": False, "bundles": ("default-ai-services",)},
    "deny-all": {"default": False, "bundles": ()},
}


class Config:
    def __init__(self, config_dir, preset, policy_file=None):
        self.dir = config_dir
        self.preset = preset
        self._policy_path = policy_file or os.path.join(config_dir, "policy")
        self._secrets_path = os.path.join(config_dir, "secrets")
        self._mtimes = (None, None)
        self._lock = threading.Lock()
        self._load()

    def _load(self):
        """(Re)reads policy and secrets; remembers mtimes for hot reload."""
        self._mtimes = tuple(self._mtime(p) for p in (self._policy_path, self._secrets_path))
        self.policy = self._load_policy()
        self.secrets = self._load_secrets()

    def _reload_if_changed(self):
        mtimes = tuple(self._mtime(p) for p in (self._policy_path, self._secrets_path))
        if mtimes != self._mtimes:
            self._load()

    def _mtime(self, path):
        try:
            return os.stat(path).st_mtime
        except OSError:
            return None

    def _check(self):
        """Hot reload so `hurdbox policy/secret ...` works on a running proxy."""
        with self._lock:
            self._reload_if_changed()

    def _load_policy(self):
        """Returns (default_allow: bool, allows: set, denies: set)."""
        preset = PRESETS[self.preset]
        default = preset["default"]
        allows = set()
        for bundle in preset["bundles"]:
            allows.update(ALLOW_BUNDLES[bundle])
        denies = set()
        path = self._policy_path
        if os.path.exists(path):
            with open(path) as f:
                for line in f:
                    line = line.split("#", 1)[0].strip()
                    parts = line.split()
                    if len(parts) == 2 and parts[0] == "allow":
                        allows.add(parts[1])
                    elif len(parts) == 2 and parts[0] == "deny":
                        denies.add(parts[1])
                    elif len(parts) == 2 and parts[0] == "bundle" and parts[1] in ALLOW_BUNDLES:
                        allows.update(ALLOW_BUNDLES[parts[1]])
                    elif len(parts) == 2 and parts[0] == "default" and parts[1] in ("allow", "deny"):
                        default = parts[1] == "allow"
                    elif line:
                        print("credproxy: bad policy line: %r" % line, file=sys.stderr)
        return default, allows, denies

    def _load_secrets(self):
        """Returns {host: secret}. File must be 0600; refuses otherwise."""
        path = os.path.join(self.dir, "secrets")
        if not os.path.exists(path):
            return {}
        mode = os.stat(path).st_mode & 0o777
        if mode != 0o600:
            print("credproxy: refusing world/group-readable secrets file %s "
                  "(chmod 600 it)" % path, file=sys.stderr)
            sys.exit(2)
        secrets = {}
        with open(path) as f:
            for line in f:
                line = line.strip()
                if not line or line.startswith("#") or "=" not in line:
                    continue
                host, _, secret = line.partition("=")
                secrets[host.strip()] = secret.strip()
        return secrets

    def allowed(self, host):
        """Denies beat allows beat the preset default. Suffix match on domains."""
        self._check()
        _, allows, denies = self.policy
        if self._match(denies, host):
            return False
        if self._match(allows, host):
            return True
        return self.policy[0]

    @staticmethod
    def _match(entries, host):
        host = host.lower().rstrip(".")
        for entry in entries:
            e = entry.lower().rstrip(".")
            if e in ("*", "**"):
                return True
            if e.startswith("**."):
                base = e[3:]
                if host == base or host.endswith("." + base):
                    return True
            elif e.startswith("*."):
                base = e[2:]
                if host.endswith("." + base):
                    return True
            elif e.startswith("."):
                if host.endswith(e):
                    return True
            elif "*" in e or "?" in e or "[" in e:
                if fnmatch.fnmatchcase(host, e):
                    return True
            elif host == e:
                return True
        return False

    def secret_for(self, host):
        self._check()
        return self.secrets.get(host)


class ProxyHandler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    config = None  # set by serve()
    upstream_scheme = "https"

    def log_message(self, fmt, *args):  # default logs to stderr per request line
        pass

    # ---- plumbing -------------------------------------------------------

    def audit(self, verdict, method, target, status, nbytes, cred):
        print("%s %s %s %s -> %s %db cred=%s"
              % (time.strftime("%Y-%m-%dT%H:%M:%S"), verdict, method, target,
                 status, nbytes, cred),
              flush=True)

    def deny(self, method, host, path):
        body = b"hurdbox credproxy: host not allowed by policy\n"
        self.send_response(403)
        self.send_header("Content-Type", "text/plain")
        self.send_header("Content-Length", str(len(body)))
        self.close_connection = True
        self.end_headers()
        if method != "HEAD":
            self.wfile.write(body)
        self.audit("DENY", method, "%s %s" % (host, path or ""), 403, len(body), "no")

    # ---- CONNECT (tunnel: policy only, bytes pass untouched) ------------

    def do_CONNECT(self):
        host, _, port = self.path.partition(":")
        if not self.config.allowed(host):
            return self.deny("CONNECT", host, "")
        try:
            upstream = socket.create_connection((host, int(port or 443)), timeout=30)
        except OSError as e:
            body = ("hurdbox credproxy: upstream connect failed: %s\n" % e).encode()
            self.send_response(502)
            self.send_header("Content-Type", "text/plain")
            self.send_header("Content-Length", str(len(body)))
            self.close_connection = True
            self.end_headers()
            self.wfile.write(body)
            self.audit("ALLOW", "CONNECT", "%s:%s" % (host, port or 443), 502, len(body), "no")
            return

        self.send_response(200, "Connection Established")
        self.end_headers()
        self.audit("ALLOW", "CONNECT", "%s:%s" % (host, port or 443), 200, 0, "tunnel")

        sock = self.connection
        self.close_connection = True

        def pump(src, dst):
            try:
                while True:
                    data = src.recv(65536)
                    if not data:
                        break
                    dst.sendall(data)
            except OSError:
                pass
            finally:
                try:
                    dst.shutdown(socket.SHUT_WR)
                except OSError:
                    pass

        threads = [threading.Thread(target=pump, args=(sock, upstream), daemon=True),
                   threading.Thread(target=pump, args=(upstream, sock), daemon=True)]
        for t in threads:
            t.start()
        for t in threads:
            t.join()

    # ---- proxied methods (absolute-form and origin-form routing) --------

    def handle_proxied(self, method):
        # Absolute form: "GET http://host:port/path" (classic forward proxy).
        if self.path.startswith("http://") or self.path.startswith("https://"):
            m = re.match(r"(https?)://([^/]+)(.*)", self.path)
            scheme, netloc, rest = m.group(1), m.group(2), m.group(3) or "/"
            host, port = self._split_netloc(netloc, 80 if scheme == "http" else 443)
        else:
            # Origin form: the proxy is the target; path is /HOST[:PORT]/REST.
            parts = self.path.lstrip("/").split("/", 1)
            if len(parts) != 2 or "." not in parts[0]:
                return self._bad_route(method)
            host, port = self._split_netloc(parts[0], None)
            scheme = self.upstream_scheme
            if port is None:
                port = 443 if scheme == "https" else 80
            rest = "/" + parts[1]

        if not self.config.allowed(host):
            return self.deny(method, host, rest)

        secret = self.config.secret_for(host)

        body = b""
        length = int(self.headers.get("Content-Length") or 0)
        if length:
            body = self.rfile.read(length)

        headers = {}
        for name, value in self.headers.items():
            if name.lower() in STRIP_REQUEST_HEADERS or name.lower() in HOP_BY_HOP:
                continue
            headers[name] = value
        headers.pop("Host", None)  # http.client sets it from the connection
        if secret:
            headers["Authorization"] = "Bearer " + secret

        try:
            status, rheaders, rbody, err = self._forward(scheme, host, port, method, rest, body, headers)
        except Exception as e:  # upstream/network failure
            err = str(e)
            status, rheaders, rbody = 502, {}, None
        if rbody is None:
            rbody = ("hurdbox credproxy: upstream failed: %s\n" % err).encode()
            status, rheaders = 502, {"Content-Type": "text/plain"}

        if secret:
            rbody = self._scrub(rbody, rheaders, secret)

        self.send_response(status)
        for name, value in rheaders.items():
            if name.lower() in HOP_BY_HOP:
                continue
            self.send_header(name, value)
        self.send_header("Content-Length", str(len(rbody)))
        self.close_connection = True
        self.end_headers()
        if method != "HEAD":
            self.wfile.write(rbody)

        self.audit("ALLOW", method, "%s %s" % (host, rest), status, len(rbody),
                   "yes" if secret else "no")

    def _forward(self, scheme, host, port, method, path, body, headers):
        if scheme == "https":
            ctx = ssl.create_default_context()
            conn = http.client.HTTPSConnection(host, port, context=ctx, timeout=60)
        else:
            conn = http.client.HTTPConnection(host, port, timeout=60)
        try:
            conn.request(method, path, body=body, headers=headers)
            resp = conn.getresponse()
            rbody = resp.read()  # decodes chunked; we re-send with fixed length
            rheaders = {name: value for name, value in resp.getheaders()
                        if name.lower() not in ("Content-Length",)}
            return resp.status, rheaders, rbody, None
        finally:
            conn.close()

    def _scrub(self, body, rheaders, secret):
        ctype = rheaders.get("Content-Type", "")
        if not ctype.startswith(SCRUB_TYPES):
            return body
        # Plain and JSON-escaped spellings of the secret.
        variants = {secret.encode(), secret.replace("\\", "\\\\").encode()}
        for v in variants:
            if v and v in body:
                body = body.replace(v, REDACTED)
        return body

    def _split_netloc(self, netloc, default_port):
        if ":" in netloc:
            host, _, port = netloc.rpartition(":")
            return host, int(port)
        return netloc, default_port

    def _bad_route(self, method):
        body = (b"hurdbox credproxy: origin-form requests must be "
                b"/HOST[:PORT]/rest (e.g. /api.anthropic.com/v1/messages)\n")
        self.send_response(404)
        self.send_header("Content-Type", "text/plain")
        self.send_header("Content-Length", str(len(body)))
        self.close_connection = True
        self.end_headers()
        if method != "HEAD":
            self.wfile.write(body)
        self.audit("BAD-ROUTE", method, "%s %s" % (self.headers.get("Host", "?"), self.path),
                   404, len(body), "no")

    def do_GET(self):
        self.handle_proxied("GET")

    def do_POST(self):
        self.handle_proxied("POST")

    def do_PUT(self):
        self.handle_proxied("PUT")

    def do_DELETE(self):
        self.handle_proxied("DELETE")

    def do_PATCH(self):
        self.handle_proxied("PATCH")

    def do_HEAD(self):
        self.handle_proxied("HEAD")

    def do_OPTIONS(self):
        self.handle_proxied("OPTIONS")


def serve(args):
    ProxyHandler.config = Config(args.config_dir, args.policy, args.policy_file)
    ProxyHandler.upstream_scheme = args.upstream_scheme
    addr, _, port = args.listen.partition(":")
    httpd = ThreadingHTTPServer((addr or "127.0.0.1", int(port)), ProxyHandler)
    print("credproxy: listening on %s:%d (policy=%s, config=%s)"
          % (*httpd.server_address, args.policy, args.config_dir), flush=True)
    try:
        httpd.serve_forever()
    except KeyboardInterrupt:
        pass


def main():
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--listen", default="127.0.0.1:8800", metavar="HOST:PORT")
    ap.add_argument("--config-dir",
                    default=os.environ.get("HURDBOX_CONFIG",
                                           os.path.expanduser("~/.config/hurdbox")))
    ap.add_argument("--policy", choices=tuple(PRESETS),
                    default="default-allowlist")
    ap.add_argument("--policy-file", metavar="PATH",
                    help="use PATH instead of CONFIG_DIR/policy")
    ap.add_argument("--upstream-scheme", choices=("http", "https"), default="https",
                    help="scheme for origin-form routed requests (default https)")
    args = ap.parse_args()
    if args.policy_file and not os.path.isfile(args.policy_file):
        ap.error("policy file not found: %s" % args.policy_file)
    serve(args)


if __name__ == "__main__":
    main()
