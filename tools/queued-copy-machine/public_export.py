"""Copy demo evidence for publication without its loopback sign-in tickets.

Only .log files are transformed. The pinned service prints a 24-byte ticket
as 48 lowercase hex digits in the root URL's t query parameter. Other bytes,
including API responses and screenshots, are copied unchanged.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import sys
import tempfile
from urllib.parse import urlsplit


MANIFEST = "public-export-manifest.json"
URL = re.compile(rb"https?://[^\s<>\"']+")
TICKET = re.compile(rb"(^|&)t=[0-9a-f]{48}(?=&|$|[),.;])")
LOOPBACK = (b"127.0.0.1", b"localhost", b"::1")


def redact_signin_urls(data):
    count = 0

    def replace(match):
        nonlocal count
        url = match.group()
        try:
            parsed = urlsplit(url)
        except ValueError:
            return url
        if parsed.hostname not in LOOPBACK or parsed.path != b"/":
            return url
        start = url.find(b"?")
        if start < 0:
            return url
        end = url.find(b"#", start)
        if end < 0:
            end = len(url)
        query, changed = TICKET.subn(rb"\1t=[redacted]", url[start + 1:end])
        count += changed
        return url[:start + 1] + query + url[end:]

    return URL.sub(replace, data), count


def export_public(source, destination):
    source = Path(source).resolve(strict=True)
    destination = Path(destination).absolute()
    if not source.is_dir() or os.path.lexists(destination):
        raise ValueError("source must be a directory and destination must be new")
    parent = destination.parent.resolve(strict=True)
    destination = parent / destination.name
    if source == destination or source in destination.parents or destination in source.parents:
        raise ValueError("source and destination must be separate")
    records = []
    # The staging directory is never the upload target. Only a complete export
    # is renamed into place; any read/write/redaction error leaves no artifact.
    with tempfile.TemporaryDirectory(prefix=".queued-copy-export-", dir=parent) as temporary:
        staging = Path(temporary) / "complete"
        staging.mkdir()
        for path in sorted(source.rglob("*")):
            if path.is_symlink():
                raise ValueError("evidence must not contain symlinks")
            if path.is_dir():
                continue
            if not path.is_file():
                raise ValueError("evidence must contain only regular files")
            relative = path.relative_to(source)
            if relative.as_posix() == MANIFEST:
                raise ValueError("source already contains an export manifest")
            raw = path.read_bytes()
            public, count = redact_signin_urls(raw) if path.suffix == ".log" else (raw, 0)
            target = staging / relative
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(public)
            records.append({
                "path": relative.as_posix(),
                "source_sha256": hashlib.sha256(raw).hexdigest(),
                "public_sha256": hashlib.sha256(public).hexdigest(),
                "source_bytes": len(raw),
                "public_bytes": len(public),
                "signin_values_redacted": count,
            })
        if not records:
            raise ValueError("source contains no evidence")
        manifest = {
            "format": 1,
            "scope": "48-hex loopback root-URL t values in .log files only",
            "files": records,
            "signin_values_redacted": sum(item["signin_values_redacted"] for item in records),
        }
        (staging / MANIFEST).write_text(json.dumps(manifest, indent=2) + "\n", encoding="utf-8")
        if os.path.lexists(destination):
            raise ValueError("destination appeared during export")
        staging.rename(destination)
    return manifest


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("source")
    parser.add_argument("destination")
    args = parser.parse_args()
    try:
        result = export_public(args.source, args.destination)
    except Exception:
        # Never include evidence values or exception text in the CI log.
        print("public artifact export failed", file=sys.stderr)
        return 1
    print(f"exported {len(result['files'])} files; "
          f"redacted {result['signin_values_redacted']} sign-in values")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
