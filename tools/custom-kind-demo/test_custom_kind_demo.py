import contextlib
import io
import json
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import threading
import unittest
from unittest import mock

import custom_kind_demo as demo


@contextlib.contextmanager
def server(handler):
    srv = ThreadingHTTPServer(("127.0.0.1", 0), handler)
    thread = threading.Thread(target=srv.serve_forever, daemon=True)
    thread.start()
    try:
        yield "http://127.0.0.1:" + str(srv.server_port)
    finally:
        srv.shutdown()
        srv.server_close()
        thread.join()


class DemoTests(unittest.TestCase):
    def test_session_page_demonstrates_both_outcomes(self):
        for status, expected in ((400, "refused"), (200, "accepted")):
            calls = []

            class Fake:
                def call(self, method, path, body=None):
                    calls.append((method, path, body))
                    if path == "/api/v0/sessions":
                        return 200, {"store": "demo-store", "seq": 7}
                    if method == "POST":
                        return 201, {"seq": 8, "id": "written"}
                    if "kind=" in path and status == 400:
                        return 400, {"error": "fixed refusal"}
                    return 200, {"events": [{"id": "written"}]}

            output = io.StringIO()
            with contextlib.redirect_stdout(output):
                self.assertEqual(demo.demonstrate(Fake(), expected), 0)
            report = json.loads(output.getvalue())
            self.assertEqual(report["filtered_status"], status)
            self.assertTrue(report["unfiltered_contains_written_event"])
            self.assertEqual(calls[1], ("POST", "/api/v0/events", {
                "kind": "x.review-bot.ready", "session": "default",
            }))
            self.assertTrue(calls[2][1].startswith("/api/v0/sessions/default/events?"))
            self.assertIn("after=7", calls[2][1])
            self.assertEqual(len(calls), 4)

    def test_proxy_disabled_and_redirect_refused(self):
        origin_calls, proxy_calls = [], []

        class Proxy(BaseHTTPRequestHandler):
            def do_GET(self):
                proxy_calls.append(self.path)
                self.send_response(500)
                self.end_headers()

            def log_message(self, *args):
                pass

        with server(Proxy) as proxy:
            class Origin(BaseHTTPRequestHandler):
                def do_GET(self):
                    origin_calls.append(self.path)
                    if self.path == "/redirect":
                        self.send_response(302)
                        self.send_header("Location", proxy + "/must-not-receive-token")
                        self.end_headers()
                    else:
                        self.send_response(200)
                        self.end_headers()
                        self.wfile.write(b'{"ok":true}')

                def log_message(self, *args):
                    pass

            with server(Origin) as origin, mock.patch.dict("os.environ", {
                "http_proxy": proxy, "HTTP_PROXY": proxy, "no_proxy": "", "NO_PROXY": "",
            }):
                api = demo.API(origin, "dummy-token-only")
                self.assertEqual(api.call("GET", "/ok"), (200, {"ok": True}))
                with self.assertRaises(demo.Stop):
                    api.call("GET", "/redirect")
        self.assertEqual(origin_calls, ["/ok", "/redirect"])
        self.assertEqual(proxy_calls, [])

    def test_refuses_remote_url_embedded_credentials_and_bad_token(self):
        for base in ("http://example.com:80", "http://name:password@127.0.0.1:80",
                     "http://127.0.0.1:80/path", "http://127.0.0.1:invalid"):
            with self.assertRaises(demo.Stop):
                demo.API(base, "dummy-token-only")
        for token in ("", "dummy\nheader", "dummy\rheader"):
            with self.assertRaises(demo.Stop):
                demo.API("http://127.0.0.1:80", token)


if __name__ == "__main__":
    unittest.main()
