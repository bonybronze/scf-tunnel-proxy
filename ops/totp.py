#!/usr/bin/env python3
"""Generate or verify RFC 6238 TOTP codes from a shared MFA secret.

The secret is read from a file, an environment variable or an otpauth URI so
it never has to appear in shell history. Nothing is written to disk and no
network call is made. Use it to prove that a leaked second factor still grants
full account access; rotate the secret afterwards.
"""
import argparse
import base64
import binascii
import hashlib
import hmac
import json
import os
import struct
import sys
import time
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

ALGORITHMS = {"SHA1": hashlib.sha1, "SHA256": hashlib.sha256, "SHA512": hashlib.sha512}
BASE32_ALPHABET = set("ABCDEFGHIJKLMNOPQRSTUVWXYZ234567")
HEX_ALPHABET = set("0123456789abcdefABCDEF")


def _decode_base32(text):
    cleaned = "".join(c for c in text.strip().upper() if c in BASE32_ALPHABET)
    if not cleaned:
        raise ValueError("base32 secret is empty")
    padding = (-len(cleaned)) % 8
    try:
        return base64.b32decode(cleaned + "=" * padding)
    except binascii.Error as error:
        raise ValueError(f"invalid base32 secret: {error}") from error


def _decode_hex(text):
    cleaned = "".join(c for c in text.strip() if c in HEX_ALPHABET)
    if not cleaned or len(cleaned) % 2:
        raise ValueError("hex secret must hold an even number of hex digits")
    return binascii.unhexlify(cleaned)


def decode_secret(text):
    """Return the raw key bytes for a base32, hex, raw or otpauth secret.

    An explicit ``base32:``, ``hex:`` or ``raw:`` prefix always wins. Without a
    prefix a hex string is preferred, then base32, then the raw UTF-8 bytes.
    """
    raw = text.strip()
    if raw.lower().startswith("otpauth://"):
        query = parse_qs(urlsplit(raw).query)
        raw = (query.get("secret") or [""])[0].strip()
        if not raw:
            raise ValueError("otpauth URI has no secret parameter")
    if ":" in raw:
        scheme, remainder = raw.split(":", 1)
        if scheme.lower() == "base32":
            return _decode_base32(remainder)
        if scheme.lower() == "hex":
            return _decode_hex(remainder)
        if scheme.lower() == "raw":
            return remainder.encode()
    cleaned = raw.replace(" ", "").replace("-", "")
    if cleaned and len(cleaned) % 2 == 0 and all(c in HEX_ALPHABET for c in cleaned):
        return _decode_hex(cleaned)
    if cleaned and all(c.upper() in BASE32_ALPHABET for c in cleaned):
        return _decode_base32(cleaned)
    if not cleaned:
        raise ValueError("MFA secret is empty")
    return cleaned.encode()


def counter_for(timestamp, period=30):
    """Return the RFC 6238 time counter for a unix timestamp."""
    if period <= 0:
        raise ValueError("period must be a positive number of seconds")
    return int(timestamp) // period


def totp_code(key, counter, digits=6, algorithm="SHA1"):
    """Return the truncated HMAC code for a time counter."""
    if algorithm not in ALGORITHMS:
        raise ValueError(f"unsupported algorithm: {algorithm}")
    if not 6 <= digits <= 10:
        raise ValueError("digits must be between 6 and 10")
    digest = hmac.new(key, struct.pack(">Q", counter), ALGORITHMS[algorithm]).digest()
    offset = digest[-1] & 0x0F
    truncated = struct.unpack(">I", digest[offset:offset + 4])[0] & 0x7FFFFFFF
    return str(truncated % (10 ** digits)).zfill(digits)


def codes(key, timestamp=None, digits=6, period=30, algorithm="SHA1", window=1):
    """Return the code of every time step around a timestamp."""
    now = time.time() if timestamp is None else timestamp
    counter = counter_for(now, period)
    steps = []
    for drift in range(-window, window + 1):
        current = counter + drift
        steps.append({
            "code": totp_code(key, current, digits, algorithm),
            "counter": current,
            "valid_from": current * period,
            "valid_until": (current + 1) * period,
        })
    return steps


def verify(key, code, timestamp=None, digits=6, period=30, algorithm="SHA1", window=1):
    """Check a code against the accepted time steps."""
    candidate = (code or "").strip()
    if not candidate:
        return False
    for step in codes(key, timestamp, digits, period, algorithm, window):
        if hmac.compare_digest(step["code"], candidate):
            return True
    return False


def read_secret(args):
    """Resolve the secret from the CLI options, environment or a file."""
    if args.secret:
        return args.secret
    if args.secret_file:
        return Path(args.secret_file).read_text(encoding="utf-8").strip()
    if args.env:
        value = os.environ.get(args.env, "")
        if not value:
            raise ValueError(f"environment variable {args.env} is empty")
        return value
    raise ValueError("no MFA secret: use --secret, --secret-file or --env")


def build_parser():
    parser = argparse.ArgumentParser(description="Generate or verify a TOTP code.")
    source = parser.add_mutually_exclusive_group(required=True)
    source.add_argument("--secret", help="base32, hex or otpauth:// secret")
    source.add_argument("--secret-file", help="file holding the secret")
    source.add_argument("--env", help="environment variable holding the secret")
    parser.add_argument("--digits", type=int, default=6)
    parser.add_argument("--period", type=int, default=30)
    parser.add_argument("--algorithm", default="SHA1", choices=sorted(ALGORITHMS))
    parser.add_argument("--at", type=float, help="unix timestamp for a fixed code")
    parser.add_argument("--verify", help="check a submitted code instead of printing one")
    parser.add_argument("--window", type=int, default=1, help="accepted time steps on each side")
    parser.add_argument("--next", action="store_true", help="also print the next time step")
    parser.add_argument("--json", action="store_true", help="print machine readable output")
    return parser


def main(argv=None):
    args = build_parser().parse_args(argv)
    try:
        key = decode_secret(read_secret(args))
    except (OSError, ValueError) as error:
        print(f"error: {error}", file=sys.stderr)
        return 2
    now = args.at if args.at is not None else time.time()
    steps = codes(key, now, args.digits, args.period, args.algorithm, args.window)
    current = steps[len(steps) // 2]
    if args.verify:
        accepted = verify(key, args.verify, now, args.digits, args.period, args.algorithm, args.window)
        if args.json:
            print(json.dumps({"valid": accepted, "code": current["code"]}))
        else:
            print("valid" if accepted else "invalid")
        return 0 if accepted else 1
    output = {
        "code": current["code"],
        "valid_from": int(current["valid_from"]),
        "valid_until": int(current["valid_until"]),
        "seconds_remaining": max(0, int(current["valid_until"] - now)),
        "counter": current["counter"],
    }
    if args.next:
        following = codes(key, current["valid_until"], args.digits, args.period, args.algorithm, 0)[0]
        output["next_code"] = following["code"]
        output["next_valid_from"] = int(following["valid_from"])
    if args.json:
        print(json.dumps(output))
    else:
        for key_name, value in output.items():
            print(f"{key_name}={value}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
