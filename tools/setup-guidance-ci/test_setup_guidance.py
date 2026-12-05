import contextlib
import io
import json
import os
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from unittest.mock import patch

import setup_guidance as demo


@contextlib.contextmanager
def server(handler):
    httpd = ThreadingHTTPServer(("127.0.0.1", 0), handler)
    thread = threading.Thread(target=httpd.serve_forever, daemon=True)
    thread.start()
    try:
        yield "http://127.0.0.1:" + str(httpd.server_port)
    finally:
        httpd.shutdown()
        thread.join()
        httpd.server_close()


class QuietHandler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass


class SetupGuidanceTests(unittest.TestCase):
    def test_each_machine_and_unknown_are_preserved(self):
        source = {
            "name": "tool",
            "found": True,
            "setup": {"product": "A tool", "install_command": "install-tool", "login_command": "tool login"},
            "runners": [
                {"runner": "a", "name": "healthy", "found": True, "login": "yes"},
                {"runner": "b", "name": "missing", "found": False, "login": "unknown", "reason": "not_installed"},
                {"runner": "c", "name": "unknown", "found": True, "login": "unknown", "reason": "no_status_command"},
                {"runner": "d", "name": "signed out", "found": True, "login": "no"},
            ],
        }
        got = demo.explain({"harnesses": [source]})["harnesses"][0]
        self.assertEqual(got["setup"], source["setup"])
        self.assertTrue(got["found"])
        rows = got["runners"]
        self.assertIsNone(rows[0]["guidance"])
        self.assertEqual(rows[1]["guidance"], {"action": "install", "command": "install-tool"})
        self.assertEqual(rows[1]["reason"], "not_installed")
        self.assertEqual(rows[2]["login"], "unknown")
        self.assertEqual(rows[2]["guidance"]["action"], "check")
        self.assertNotIn("command", rows[2]["guidance"])
        self.assertEqual(rows[2]["guidance"]["access"], "subscription")
        self.assertEqual(rows[3]["guidance"], {"action": "login", "access": "subscription", "command": "tool login"})
        self.assertNotIn("guidance", source["runners"][0])

    def test_no_login_guidance_without_own_login(self):
        self.assertIsNone(demo.guidance({"setup": {"product": "shell"}}, {"found": True, "login": "unknown"}))
        self.assertNotIn("command", demo.guidance({"setup": {"product": "shell"}}, {"found": False, "login": "unknown"}))

    def test_older_control_fails_clearly(self):
        with patch.object(demo, "fetch", return_value={"harnesses": [{"name": "tool", "runners": []}]}):
            with contextlib.redirect_stderr(io.StringIO()) as err:
                self.assertEqual(demo.main([]), 1)
        self.assertEqual(err.getvalue(), "Could not read setup guidance from local control.\n")

    def test_one_get_no_proxy_and_no_credential_output(self):
        requests, proxy_requests = [], []

        class Target(QuietHandler):
            def do_GET(self):
                requests.append((self.command, self.path, self.headers.get("Authorization")))
                body = json.dumps({"harnesses": []}).encode()
                self.send_response(200)
                self.end_headers()
                self.wfile.write(body)

        class Proxy(QuietHandler):
            def do_GET(self):
                proxy_requests.append(self.headers.get("Authorization"))
                self.send_response(502)
                self.end_headers()

        with server(Target) as target, server(Proxy) as proxy:
            with patch.dict(os.environ, {
                "AGENTBUS_TOKEN": "dummy-local-token", "http_proxy": proxy, "HTTP_PROXY": proxy,
                "all_proxy": proxy, "ALL_PROXY": proxy, "no_proxy": "", "NO_PROXY": "",
            }):
                with contextlib.redirect_stdout(io.StringIO()) as out:
                    self.assertEqual(demo.main(["--server", target]), 0)
        self.assertEqual(requests, [("GET", "/api/v0/harnesses", "Bearer dummy-local-token")])
        self.assertEqual(proxy_requests, [])
        self.assertNotIn("dummy-local-token", out.getvalue())

    def test_redirect_does_not_forward_credential(self):
        requests = []

        class Destination(QuietHandler):
            def do_GET(self):
                requests.append(self.headers.get("Authorization"))
                self.send_response(200)
                self.end_headers()

        with server(Destination) as destination:
            class Redirect(QuietHandler):
                def do_GET(self):
                    self.send_response(302)
                    self.send_header("Location", destination + "/stolen")
                    self.end_headers()

            with server(Redirect) as origin:
                with patch.dict(os.environ, {"AGENTBUS_TOKEN": "dummy-local-token"}):
                    with contextlib.redirect_stderr(io.StringIO()) as err:
                        self.assertEqual(demo.main(["--server", origin]), 1)
        self.assertEqual(requests, [])
        self.assertNotIn("dummy-local-token", err.getvalue())

    def test_refuses_nonlocal_and_embedded_credentials(self):
        for url in ["https://example.com", "http://example.com", "http://user:secret@localhost", "http://localhost/path"]:
            with self.subTest(url=url), self.assertRaises(ValueError):
                demo.fetch(url, "dummy-local-token")


if __name__ == "__main__":
    unittest.main()
