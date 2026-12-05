"""Local owner-token prototype for #64; read-only API, no GitHub operations."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import sys
import tempfile
import urllib.error
import urllib.parse
import urllib.request


class Stop(Exception):
    pass


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        raise Stop("The local API redirected; no credentials were forwarded.")


class API:
    def __init__(self, base, token):
        url = urllib.parse.urlsplit(base)
        if (url.scheme != "http" or url.hostname not in ("127.0.0.1", "::1", "localhost")
                or url.username or url.password or url.path or url.query or url.fragment):
            raise Stop("Use a loopback http://host:port URL for this owner-token prototype.")
        self.base, self.token = base, token
        # The owner token belongs only to this loopback control. Environment
        # proxies must not receive it, even if NO_PROXY is empty or absent.
        self.opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect)

    def open(self, path):
        request = urllib.request.Request(self.base + path, headers={
            "Authorization": "Bearer " + self.token,
            "User-Agent": "review-draft-prototype/1",
        })
        return self.opener.open(request, timeout=30)

    def get(self, path):
        with self.open(path) as reply:
            return json.load(reply)


def atomic_json(path, value):
    """A crash before replacement leaves the previous complete file in place."""
    fd, temporary = tempfile.mkstemp(prefix=".pending-", dir=path.parent)
    try:
        with os.fdopen(fd, "w", encoding="utf-8", newline="\n") as out:
            json.dump(value, out, indent=2, sort_keys=True)
            out.write("\n")
            out.flush()
            os.fsync(out.fileno())
        os.replace(temporary, path)
    finally:
        if os.path.exists(temporary):
            os.unlink(temporary)


def cursor(value):
    store, sep, seq = value.rpartition("/")
    if not sep or not store or not seq.isdecimal():
        raise Stop("A cursor must be the store id and non-negative sequence, separated by /.")
    return store, int(seq)


def frames(reply):
    frame = {}
    for raw in reply:
        line = raw.decode("utf-8").rstrip("\r\n")
        if not line:
            if frame:
                yield frame
            frame = {}
        elif not line.startswith(":"):
            key, sep, value = line.partition(":")
            if sep:
                value = value.removeprefix(" ")
                if key == "data" and key in frame:
                    frame[key] += "\n" + value
                else:
                    frame[key] = value


def draft(api, frame, session, output):
    if frame.get("event") == "events.dropped":
        raise Stop("The record reports lost events. Reconcile the gap before continuing.")
    if frame.get("event") != "turn.ended":
        raise Stop("The server did not honor the turn.ended filter; use the candidate build.")
    store, seq = cursor(frame["id"])
    ended = json.loads(frame["data"])
    turn_id = ended["turn"]
    escaped = urllib.parse.quote(turn_id, safe="")
    record = api.get("/api/v0/turns/" + escaped)
    if record["store"] != store:
        raise Stop("The store changed while reading the turn; no cursor was advanced.")
    turn = record["turn"]
    if turn["session"] != session:
        return None
    if turn["state"] != "finished":
        return {"action": "skipped", "reason": "turn did not finish successfully", "turn": turn_id}

    key = hashlib.sha256(("review-draft-v1\0" + store + "\0" + turn_id).encode()).hexdigest()
    path = output / ("review-" + key + ".json")
    trigger = {"store": store, "seq": seq, "turn": turn_id}
    if path.exists():
        previous = json.loads(path.read_text(encoding="utf-8"))
        if previous.get("trigger") != trigger:
            raise Stop("An existing draft does not match this trigger; leave it for inspection.")
        return {"action": "existing", "turn": turn_id, "file": path.name}

    summary = api.get("/api/v0/turns/" + escaped + "/diff")
    files = summary.get("files")
    if not files or not files.get("isolated") or not files.get("count"):
        return {"action": "skipped", "reason": "no recorded Copy changes to review", "turn": turn_id}
    changes, before = [], None
    seen = set()
    while True:
        query = "" if before is None else "?" + urllib.parse.urlencode({"before": before})
        page = api.get("/api/v0/turns/" + escaped + "/changes" + query)
        if page["store"] != store or page.get("error") or page.get("truncated"):
            raise Stop("The full changes could not be read; no partial review draft was written.")
        changes.extend(page["changes"])
        before = page.get("next_before")
        if before is None:
            break
        if before in seen:
            raise Stop("The changes cursor did not progress.")
        seen.add(before)
    if len(changes) != files["count"]:
        raise Stop("The changes count changed; retry before preparing the draft.")
    missing = [c["path"] for c in changes if c.get("diff_left_out")]
    atomic_json(path, {
        "schema": "review-draft-prototype/v1",
        "trigger": trigger,
        "source_session": session,
        "task": turn.get("prompt", ""),
        "review_instruction": "Review these changes against the requested task. Report actionable "
                              "defects with evidence. This draft is not a completed review.",
        "changes": sorted(changes, key=lambda c: c["path"]),
        "files_requiring_separate_inspection": missing,
        "complete_text_diffs": not missing,
    })
    return {"action": "draft", "turn": turn_id, "file": path.name}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--session", required=True, help="Only draft reviews for this source session.")
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--cursor", help="Explicit store/sequence, overriding the saved cursor.")
    parser.add_argument("--once", action="store_true", help="Stop after handling one source turn.")
    args = parser.parse_args()
    token = os.environ.get("AGENTBUS_TOKEN")
    if not token:
        raise Stop("Set AGENTBUS_TOKEN to the local owner's token.")
    api = API(os.environ.get("AGENTBUS_URL", ""), token)
    args.output.mkdir(mode=0o700, parents=True, exist_ok=True)
    saved = args.output / "cursor.json"
    if saved.exists():
        previous = json.loads(saved.read_text(encoding="utf-8"))
        if previous["session"] != args.session:
            raise Stop("Use a different output folder for each source session.")
    if args.cursor:
        store, after = cursor(args.cursor)
    elif saved.exists():
        store, after = previous["store"], previous["seq"]
    else:
        snapshot = api.get("/api/v0/sessions")
        store, after = snapshot["store"], snapshot["seq"]
    # Preserve the chosen starting point before connecting. If the first
    # stream fails before any frame, restarting must not take a new snapshot
    # and skip completions that arrived while this client was disconnected.
    atomic_json(saved, {"session": args.session, "store": store, "seq": after})
    query = urllib.parse.urlencode({"store": store, "after": after, "kind": "turn.ended"})
    with api.open("/api/v0/events?" + query) as reply:
        print(json.dumps({"action": "listening", "store": store, "after": after}), flush=True)
        for frame in frames(reply):
            next_store, seq = cursor(frame["id"])
            if next_store != store:
                raise Stop("The stream changed stores; no cursor was advanced.")
            if seq <= after:
                continue
            result = draft(api, frame, args.session, args.output)
            # Draft first, cursor second: replay after a crash sees the same file.
            atomic_json(saved, {"session": args.session, "store": store, "seq": seq})
            after = seq
            if result:
                print(json.dumps(result), flush=True)
                if args.once:
                    return
    raise Stop("The stream ended. Run the same command to resume from its saved cursor.")


if __name__ == "__main__":
    try:
        main()
    except Stop as error:
        print(str(error), file=sys.stderr)
        sys.exit(1)
    except urllib.error.HTTPError as error:
        print(f"The API returned HTTP {error.code}; the failed action remains retryable.", file=sys.stderr)
        sys.exit(1)
    except (OSError, ValueError, KeyError):
        # Exceptions can contain request details. Keep error wording fixed.
        print("The draft could not finish. Check the local API and rerun to resume.", file=sys.stderr)
        sys.exit(1)
