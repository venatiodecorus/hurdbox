#!/usr/bin/env python3
"""Echo upstream for credproxy tests.

Replies to every request with a JSON dump of the method, path, headers and body.
With --tls CERT KEY, the same server is wrapped in TLS (self-signed is fine; the
test client uses curl -k), which lets the CONNECT-tunnel path be exercised
end-to-end.
"""
import argparse
import json
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


class Echo(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def _echo(self, method):
        body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
        doc = {
            "method": method,
            "path": self.path,
            "headers": dict(self.headers.items()),
            "body": body.decode("utf-8", "replace"),
        }
        payload = json.dumps(doc, indent=1).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        if method != "HEAD":
            self.wfile.write(payload)

    def do_GET(self):
        self._echo("GET")

    def do_POST(self):
        self._echo("POST")

    def do_PUT(self):
        self._echo("PUT")

    def do_DELETE(self):
        self._echo("DELETE")

    def do_HEAD(self):
        self._echo("HEAD")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--listen", required=True, metavar="HOST:PORT")
    ap.add_argument("--tls-cert")
    ap.add_argument("--tls-key")
    args = ap.parse_args()

    host, _, port = args.listen.partition(":")
    httpd = ThreadingHTTPServer((host, int(port)), Echo)
    if args.tls_cert:
        import ssl
        ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        ctx.load_cert_chain(args.tls_cert, args.tls_key)
        httpd.socket = ctx.wrap_socket(httpd.socket, server_side=True)
    httpd.serve_forever()


if __name__ == "__main__":
    main()
