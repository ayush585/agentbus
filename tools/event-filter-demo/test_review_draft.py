import io
import json
from pathlib import Path
import tempfile
import unittest

from review_draft import Stop, draft, frames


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


class ReviewDraftTest(unittest.TestCase):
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
