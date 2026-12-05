from contextlib import contextmanager, redirect_stdout
from http.server import BaseHTTPRequestHandler, HTTPServer
import io
import json
import os
from pathlib import Path
import tempfile
import threading
import unittest
from unittest.mock import patch

from review_draft import API, Stop, draft, frames, main


class FakeAPI:
    def __init__(self):
        self.calls = []
        self.turn = {"session": "source", "state": "finished", "prompt": "Fix the calculation",
                     "reply": "AUTHOR CLAIM MUST NOT APPEAR", "replies": ["AUTHOR TRANSCRIPT"]}
        self.pages = [
            {"store": "store1", "changes": [{"path": "b.py", "diff": "-old\n+new"}], "next_before": 1},
            {"store": "store1", "changes": [{"path": "a.py", "diff": "-bad\n+good"}], "next_before": None},
        ]

    def get(self, path):
        self.calls.append(path)
        if "/changes" in path:
            return self.pages[1 if "before=" in path else 0]
        if path.endswith("/diff"):
            return {"files": {"isolated": True, "count": 2}}
        return {"store": "store1", "turn": self.turn}


def ended(kind="turn.ended"):
    return {"event": kind, "id": "store1/25", "data": '{"turn":"t_done"}'}


@contextmanager
def local_server(label, redirect=None):
    calls = []

    class Handler(BaseHTTPRequestHandler):
        def do_GET(self):
            calls.append((self.path, self.headers.get("Authorization")))
            self.send_response(302 if redirect else 200)
            if redirect:
                self.send_header("Location", redirect)
            self.end_headers()
            self.wfile.write(json.dumps({"destination": label}).encode())

        def log_message(self, *args):
            pass

    with HTTPServer(("127.0.0.1", 0), Handler) as server:
        thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": 0.01}, daemon=True)
        thread.start()
        try:
            yield f"http://127.0.0.1:{server.server_port}", calls
        finally:
            server.shutdown()
            thread.join()


class ReviewDraftTest(unittest.TestCase):
    def test_restart_before_first_frame_keeps_initial_snapshot(self):
        class ReconnectingAPI:
            def __init__(self):
                self.snapshot_reads = 0
                self.streams = []

            def get(self, path):
                self.snapshot_reads += 1
                if self.snapshot_reads != 1:
                    raise AssertionError("a new snapshot would skip the completion during downtime")
                return {"store": "store1", "seq": 7}

            def open(self, path):
                self.streams.append(path)
                if len(self.streams) == 1:
                    raise OSError("connection failed before its first frame")
                return io.BytesIO(b'id: store1/8\nevent: turn.ended\ndata: {"turn":"t_new"}\n\n')

        with tempfile.TemporaryDirectory() as directory:
            api = ReconnectingAPI()
            argv = ["review_draft.py", "--session", "source", "--output", directory, "--once"]
            with patch("sys.argv", argv), patch.dict(os.environ, {"AGENTBUS_TOKEN": "dummy-token"}), \
                    patch("review_draft.API", return_value=api), redirect_stdout(io.StringIO()):
                with self.assertRaises(OSError):
                    main()
                saved = Path(directory) / "cursor.json"
                self.assertEqual(json.loads(saved.read_text())["seq"], 7)
                with patch("review_draft.draft", return_value={"action": "draft"}) as prepare:
                    main()
                self.assertEqual(prepare.call_args.args[1]["id"], "store1/8")
            self.assertEqual(api.snapshot_reads, 1)
            self.assertIn("after=7", api.streams[1])
            self.assertEqual(json.loads(saved.read_text())["seq"], 8)

    def test_owner_token_never_uses_environment_proxy(self):
        with local_server("proxy") as (proxy, proxy_calls), local_server("control") as (base, calls):
            with patch.dict(os.environ, {
                "http_proxy": proxy, "HTTP_PROXY": proxy, "no_proxy": "", "NO_PROXY": "",
            }):
                result = API(base, "dummy-owner-token").get("/api/v0/sessions")
            self.assertEqual(result, {"destination": "control"})
            self.assertEqual(calls, [("/api/v0/sessions", "Bearer dummy-owner-token")])
            self.assertEqual(proxy_calls, [])

    def test_owner_token_never_follows_redirect(self):
        with local_server("other") as (other, calls), local_server("control", other) as (base, _):
            with self.assertRaises(Stop):
                API(base, "dummy-owner-token").get("/api/v0/sessions")
            self.assertEqual(calls, [])

    def test_replay_is_one_draft_and_excludes_authors_answer(self):
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory)
            api = FakeAPI()
            first = draft(api, ended(), "source", output)
            raw = (output / first["file"]).read_text()
            self.assertNotIn("AUTHOR", raw)
            self.assertEqual([c["path"] for c in json.loads(raw)["changes"]], ["a.py", "b.py"])
            replay = draft(api, ended(), "source", output)
            self.assertEqual(replay["action"], "existing")
            self.assertEqual(first["file"], replay["file"])
            self.assertEqual(raw, (output / first["file"]).read_text())
            self.assertEqual(len(list(output.glob("review-*.json"))), 1)

    def test_gap_or_unfiltered_server_does_not_write_a_draft(self):
        with tempfile.TemporaryDirectory() as directory:
            for kind in ("events.dropped", "model.requested"):
                with self.assertRaises(Stop):
                    draft(FakeAPI(), ended(kind), "source", Path(directory))
            self.assertEqual(list(Path(directory).iterdir()), [])

    def test_partial_changes_fail_before_draft(self):
        with tempfile.TemporaryDirectory() as directory:
            api = FakeAPI()
            api.pages[1]["truncated"] = True
            with self.assertRaises(Stop):
                draft(api, ended(), "source", Path(directory))
            self.assertEqual(list(Path(directory).iterdir()), [])

    def test_other_session_and_failed_turn_do_not_trigger_review(self):
        with tempfile.TemporaryDirectory() as directory:
            api = FakeAPI()
            self.assertIsNone(draft(api, ended(), "other", Path(directory)))
            api.turn["state"] = "failed"
            self.assertEqual(draft(api, ended(), "source", Path(directory))["action"], "skipped")
            self.assertEqual(list(Path(directory).iterdir()), [])

    def test_sse_heartbeat_and_multiline_data(self):
        raw = b": ping\n\nid: store1/25\nevent: turn.ended\ndata: {\ndata: \"turn\":\"t_done\"}\n\n"
        parsed = list(frames(io.BytesIO(raw)))
        self.assertEqual(json.loads(parsed[0]["data"]), {"turn": "t_done"})
        self.assertEqual(len(parsed), 1)


if __name__ == "__main__":
    unittest.main()
