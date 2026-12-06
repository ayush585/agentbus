import hashlib
import json
from pathlib import Path
import tempfile
import unittest
from unittest import mock

import public_export


class PublicExportTests(unittest.TestCase):
    def test_multiple_links_and_query_positions(self):
        ticket = b"a" * 48
        data = (b"first http://127.0.0.1:8787/?t=" + ticket + b"\r\n"
                b"(https://localhost/?keep=yes&t=" + ticket + b"&next=ok)\n"
                b"http://[::1]:1234/?t=" + ticket + b"#section\n"
                b"http://127.0.0.1/?t=" + ticket + b"&t=" + ticket + b"\n")
        public, count = public_export.redact_signin_urls(data)
        self.assertEqual(count, 5)
        self.assertEqual(public, data.replace(ticket, b"[redacted]"))

    def test_unrelated_queries_and_text_are_unchanged(self):
        ticket = b"b" * 48
        data = (b"plain ?t=" + ticket + b"\n"
                b"http://127.0.0.1/?token=" + ticket + b"\n"
                b"http://127.0.0.1/?at=" + ticket + b"\n"
                b"http://127.0.0.1/path?t=" + ticket + b"\n"
                b"http://example.test/?t=" + ticket + b"\n"
                b"http://127.0.0.1/?t=timeline\n"
                b"http://127.0.0.1/?t=" + ticket + b"0\n")
        self.assertEqual(public_export.redact_signin_urls(data), (data, 0))

    def test_preserves_source_api_png_and_ordinary_bytes(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            source = root / "raw"
            source.mkdir()
            ticket = b"c" * 48
            link = b"http://127.0.0.1:1234/?t=" + ticket
            contents = {
                "control.log": b"ordinary log bytes\xff\r\n" + link + b"\n",
                "process.log": b"PASS\r\n",
                "waiting-api.json": b'{"example":"' + link + b'"}\n',
                "waiting.png": b"\x89PNG\r\n\x1a\n\x00\xff" + link,
                "nested/note.txt": b"ordinary bytes\x00\xff\n",
            }
            for name, data in contents.items():
                path = source / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_bytes(data)
            destination = root / "public"
            result = public_export.export_public(source, destination)
            self.assertEqual(result["signin_values_redacted"], 1)
            self.assertEqual(json.loads((destination / public_export.MANIFEST).read_text()), result)
            self.assertNotIn(ticket.decode(), json.dumps(result))
            for entry in result["files"]:
                name = entry["path"]
                original = contents[name]
                expected = original.replace(ticket, b"[redacted]") if name == "control.log" else original
                self.assertEqual((source / name).read_bytes(), original)
                self.assertEqual((destination / name).read_bytes(), expected)
                self.assertEqual(entry["source_sha256"], hashlib.sha256(original).hexdigest())
                self.assertEqual(entry["public_sha256"], hashlib.sha256(expected).hexdigest())
                self.assertEqual(entry["signin_values_redacted"], int(name == "control.log"))

    def test_read_failure_does_not_publish_partial_export(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            source = root / "raw"
            source.mkdir()
            (source / "a.txt").write_bytes(b"copied before failure")
            (source / "b.log").write_bytes(b"still original")
            destination = root / "public"
            original_read = Path.read_bytes

            def fail_second(path):
                if path == source / "b.log":
                    raise OSError("simulated read failure")
                return original_read(path)

            with mock.patch.object(Path, "read_bytes", fail_second):
                with self.assertRaises(OSError):
                    public_export.export_public(source, destination)
            self.assertFalse(destination.exists())
            self.assertEqual(list(root.iterdir()), [source])
            self.assertEqual((source / "a.txt").read_bytes(), b"copied before failure")
            self.assertEqual((source / "b.log").read_bytes(), b"still original")

    def test_existing_destination_and_nested_destination_are_rejected(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            source = root / "raw"
            source.mkdir()
            (source / "process.log").write_bytes(b"PASS\n")
            destination = root / "public"
            destination.mkdir()
            (destination / "keep").write_bytes(b"untouched")
            with self.assertRaises(ValueError):
                public_export.export_public(source, destination)
            self.assertEqual((destination / "keep").read_bytes(), b"untouched")
            with self.assertRaises(ValueError):
                public_export.export_public(source, source / "public")
            self.assertFalse((source / "public").exists())

    def test_symlink_evidence_is_rejected_without_publication(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            source = root / "raw"
            source.mkdir()
            (root / "private").write_bytes(b"not evidence")
            (source / "linked.log").symlink_to(root / "private")
            with self.assertRaises(ValueError):
                public_export.export_public(source, root / "public")
            self.assertFalse((root / "public").exists())


if __name__ == "__main__":
    unittest.main()
