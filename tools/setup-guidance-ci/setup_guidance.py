#!/usr/bin/env python3
"""Read local setup guidance without executing commands. Login advice is for
subscription (own-login) access; key access does not require that login."""

import argparse
import json
import os
import sys
import urllib.error
import urllib.parse
import urllib.request


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def fetch(server, token):
    url = urllib.parse.urlsplit(server)
    if (
        url.scheme != "http"
        or url.hostname not in {"127.0.0.1", "::1", "localhost"}
        or url.username is not None
        or url.password is not None
        or url.path not in {"", "/"}
        or url.query
        or url.fragment
        or not token
        or "\r" in token
        or "\n" in token
    ):
        raise ValueError("invalid connection")
    # Local credentials must never follow a redirect or an environment proxy.
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())
    request = urllib.request.Request(
        server.rstrip("/") + "/api/v0/harnesses",
        headers={"Authorization": "Bearer " + token, "Accept": "application/json"},
        method="GET",
    )
    with opener.open(request, timeout=20) as response:
        return json.load(response)


def guidance(harness, runner):
    setup = harness["setup"]
    if not runner["found"]:
        if setup.get("install_command"):
            return {"action": "install", "command": setup["install_command"]}
        return {"action": "check", "message": "No install command is supplied by the registry."}
    if not setup.get("login_command"):
        return None
    if runner["login"] == "no":
        return {"action": "login", "access": "subscription", "command": setup["login_command"]}
    if runner["login"] == "unknown":
        return {
            "action": "check",
            "access": "subscription",
            "message": "Own-login status is unknown. Check the tool on this machine for subscription access; this is not a signed-out report.",
        }
    return None


def explain(payload):
    result = []
    for harness in payload["harnesses"]:
        if "setup" not in harness:
            raise ValueError("setup metadata is unavailable")
        rows = []
        for runner in harness["runners"]:
            rows.append({**runner, "guidance": guidance(harness, runner)})
        result.append({**harness, "runners": rows})
    return {"harnesses": result}


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--server", default=os.environ.get("AGENTBUS_URL", "http://127.0.0.1:7777"))
    args = parser.parse_args(argv)
    try:
        result = explain(fetch(args.server, os.environ.get("AGENTBUS_TOKEN", "")))
    except (OSError, ValueError, KeyError, TypeError, UnicodeError):
        print("Could not read setup guidance from local control.", file=sys.stderr)
        return 1
    # JSON escapes machine names and other terminal control characters.
    print(json.dumps(result, indent=2, ensure_ascii=True))
    return 0


if __name__ == "__main__":
    sys.exit(main())
