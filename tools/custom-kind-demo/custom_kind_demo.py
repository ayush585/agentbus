"""Write one test event to a disposable local control, then select it by kind."""

import argparse
import json
import os
import sys
import urllib.error
import urllib.parse
import urllib.request

KIND = "x.review-bot.ready"


class Stop(Exception):
    pass


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        raise Stop("The local API redirected; no credentials were forwarded.")


class API:
    def __init__(self, base, token):
        try:
            url = urllib.parse.urlsplit(base)
            port = url.port
        except ValueError:
            raise Stop("Use a loopback HTTP URL with an explicit port.") from None
        if (url.scheme != "http" or url.hostname not in ("127.0.0.1", "::1", "localhost")
                or not port or url.username or url.password or url.path or url.query or url.fragment):
            raise Stop("Use a loopback HTTP URL with an explicit port.")
        if not token or "\r" in token or "\n" in token:
            raise Stop("Set AGENTBUS_TOKEN to this disposable control's owner token.")
        self.base, self.token = base, token
        self.opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect)

    def call(self, method, path, body=None):
        data = None if body is None else json.dumps(body).encode()
        request = urllib.request.Request(self.base + path, data=data, method=method, headers={
            "Authorization": "Bearer " + self.token,
            "Content-Type": "application/json",
            "User-Agent": "custom-kind-demo/1",
        })
        try:
            response = self.opener.open(request, timeout=10)
        except urllib.error.HTTPError as response:
            return self.read(response)
        return self.read(response)

    @staticmethod
    def read(response):
        with response:
            raw = response.read(1 << 20)
            return response.status, json.loads(raw)


def demonstrate(api, expected):
    status, snapshot = api.call("GET", "/api/v0/sessions")
    if status != 200:
        raise Stop("Cannot read the disposable control's cursor.")
    status, written = api.call("POST", "/api/v0/events", {"kind": KIND, "session": "default"})
    if status != 201:
        raise Stop("Control did not accept the demo event.")
    query = {"store": snapshot["store"], "after": str(written["seq"] - 1), "limit": "1"}
    base = "/api/v0/sessions/default/events?"
    filtered_status, filtered = api.call("GET", base + urllib.parse.urlencode(dict(query, kind=KIND)))
    plain_status, plain = api.call("GET", base + urllib.parse.urlencode(query))
    if plain_status != 200 or [e["id"] for e in plain["events"]] != [written["id"]]:
        raise Stop("The unfiltered page did not return the event just written.")
    if filtered_status == 200:
        if [e["id"] for e in filtered["events"]] != [written["id"]]:
            raise Stop("The filtered page did not return exactly the event just written.")
        outcome = "accepted"
    elif filtered_status == 400:
        outcome = "refused"
    else:
        raise Stop("The filtered page returned an unexpected status.")
    print(json.dumps({
        "kind": KIND,
        "write_status": status,
        "unfiltered_contains_written_event": True,
        "filtered_status": filtered_status,
        "outcome": outcome,
        "matches_expected": outcome == expected,
    }, sort_keys=True))
    return 0 if outcome == expected else 1


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--url", required=True)
    parser.add_argument("--expect", choices=("accepted", "refused"), default="accepted")
    args = parser.parse_args()
    try:
        return demonstrate(API(args.url, os.environ.get("AGENTBUS_TOKEN", "")), args.expect)
    except Stop as error:
        print(str(error), file=sys.stderr)
    except Exception:
        print("The local demo could not complete; no server or credential details were printed.", file=sys.stderr)
    return 2


if __name__ == "__main__":
    raise SystemExit(main())
