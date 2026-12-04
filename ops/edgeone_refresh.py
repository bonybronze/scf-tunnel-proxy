#!/usr/bin/env python3
"""Refresh an EdgeOne preview cookie without deploying or restarting the proxy."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import urllib.error
import urllib.request


def load_api_token(token_file=None):
    if token_file:
        return Path(token_file).read_text().strip()
    if os.environ.get("EDGEONE_PAGES_API_TOKEN"):
        return os.environ["EDGEONE_PAGES_API_TOKEN"].strip()
    name = hashlib.sha256(b"eo_token").hexdigest()
    path = Path.home() / ".edgeone" / name
    return json.loads(path.read_text())["value"]["Token"].strip()


def refresh(host, token, base_url="https://pages-api.cloud.tencent.com/v1"):
    request = urllib.request.Request(base_url, data=json.dumps({"Action": "DescribePagesEncipherToken", "Text": host}).encode(),
        headers={"Content-Type": "application/json", "Authorization": "Bearer " + token})
    try:
        with urllib.request.urlopen(request, timeout=20) as response:
            data = json.load(response)
    except urllib.error.HTTPError as error:
        raise RuntimeError(f"EdgeOne preview refresh returned HTTP {error.code}") from None
    payload = data.get("Data", {}).get("Response", data)
    access_token = payload.get("Token", "")
    timestamp = payload.get("Timestamp", "")
    if data.get("Code") not in (None, 0) or not isinstance(access_token, str) or not re.fullmatch(r"[A-Za-z0-9_-]{8,512}", access_token) or not re.fullmatch(r"[0-9]{9,13}", str(timestamp)):
        raise RuntimeError("EdgeOne preview refresh returned invalid token data")
    return f"eo_token={access_token}; eo_time={timestamp}"


def write_cookie(path, cookie, group=None):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    temporary = path.with_name("." + path.name + ".new")
    temporary.touch(mode=0o640, exist_ok=True)
    temporary.write_text(cookie + "\n")
    if group:
        shutil.chown(temporary, group=group)
    os.replace(temporary, path)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--host", required=True)
    parser.add_argument("--output", required=True)
    parser.add_argument("--token-file")
    parser.add_argument("--group")
    parser.add_argument("--base-url", default="https://pages-api.cloud.tencent.com/v1")
    args = parser.parse_args()
    cookie = refresh(args.host, load_api_token(args.token_file), args.base_url)
    write_cookie(args.output, cookie, args.group)
    print("EdgeOne preview cookie refreshed; proxy restart was not required")
