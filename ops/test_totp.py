import importlib.util
import io
import json
import os
import tempfile
import unittest
from contextlib import redirect_stdout
from pathlib import Path

SPEC = importlib.util.spec_from_file_location("totp", Path(__file__).with_name("totp.py"))
totp = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(totp)

# RFC 6238 appendix B test vectors.
SHA1_SECRET = b"12345678901234567890"
SHA256_SECRET = b"12345678901234567890123456789012"
SHA512_SECRET = b"1234567890123456789012345678901234567890123456789012345678901234"
SHA1_VECTORS = [
    (59, "94287082"),
    (1111111109, "07081804"),
    (1111111111, "14050471"),
    (1234567890, "89005924"),
    (2000000000, "69279037"),
    (20000000000, "65353130"),
]


class TOTPTests(unittest.TestCase):
    def test_rfc6238_sha1_vectors(self):
        for timestamp, expected in SHA1_VECTORS:
            counter = totp.counter_for(timestamp, 30)
            self.assertEqual(totp.totp_code(SHA1_SECRET, counter, 8, "SHA1"), expected)

    def test_rfc6238_sha256_and_sha512_vectors(self):
        self.assertEqual(totp.totp_code(SHA256_SECRET, totp.counter_for(59, 30), 8, "SHA256"), "46119246")
        self.assertEqual(totp.totp_code(SHA512_SECRET, totp.counter_for(59, 30), 8, "SHA512"), "90693936")

    def test_code_depends_only_on_the_time_step(self):
        first = totp.codes(SHA1_SECRET, 59, window=0)[0]["code"]
        second = totp.codes(SHA1_SECRET, 45, window=0)[0]["code"]
        third = totp.codes(SHA1_SECRET, 90, window=0)[0]["code"]
        self.assertEqual(first, second)
        self.assertNotEqual(first, third)

    def test_hex_base32_and_otpauth_secrets_agree(self):
        hex_secret = SHA1_SECRET.hex()
        base32_secret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
        otpauth = "otpauth://totp/Example:admin?secret=" + base32_secret + "&issuer=Example"
        expected = totp.totp_code(SHA1_SECRET, totp.counter_for(59, 30), 8, "SHA1")
        for secret in (hex_secret, base32_secret, otpauth, "base32:" + base32_secret, "hex:" + hex_secret):
            self.assertEqual(totp.decode_secret(secret), SHA1_SECRET)
            self.assertEqual(totp.totp_code(totp.decode_secret(secret), totp.counter_for(59, 30), 8, "SHA1"), expected)

    def test_unpadded_and_lowercase_base32_is_accepted(self):
        padded = "JBSWY3DPEHPK3PXP"
        self.assertEqual(totp.decode_secret(padded.lower()), totp.decode_secret(padded))

    def test_leaked_hex_secret_shape_is_accepted(self):
        leaked = "18bf457147fd2f3bcf6d5eed12fd509a"
        key = totp.decode_secret(leaked)
        self.assertEqual(len(key), 16)
        self.assertEqual(totp.totp_code(key, totp.counter_for(59, 30), 6, "SHA1"),
                         totp.totp_code(totp.decode_secret("hex:" + leaked), totp.counter_for(59, 30), 6, "SHA1"))

    def test_verify_accepts_the_current_step_and_neighbours_only(self):
        key = SHA1_SECRET
        now = 1111111109
        good = totp.totp_code(key, totp.counter_for(now, 30), 6, "SHA1")
        self.assertTrue(totp.verify(key, good, now, window=1))
        self.assertFalse(totp.verify(key, good, now + 300, window=0))
        self.assertFalse(totp.verify(key, "000000", now, window=1))
        self.assertFalse(totp.verify(key, "", now, window=1))

    def test_json_output_reports_the_live_window(self):
        stdout = io.StringIO()
        with redirect_stdout(stdout):
            self.assertEqual(totp.main(["--secret", "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", "--at", "59", "--json"]), 0)
        payload = json.loads(stdout.getvalue())
        self.assertEqual(payload["code"], "287082")
        self.assertEqual(payload["valid_from"], 30)
        self.assertEqual(payload["valid_until"], 60)
        self.assertEqual(payload["seconds_remaining"], 1)
        self.assertEqual(payload["counter"], 1)

    def test_secret_can_come_from_a_file_or_environment(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "secret.txt"
            path.write_text("GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ\n")
            stdout = io.StringIO()
            with redirect_stdout(stdout):
                self.assertEqual(totp.main(["--secret-file", str(path), "--at", "59", "--json"]), 0)
            self.assertEqual(json.loads(stdout.getvalue())["code"], "287082")
        previous = os.environ.get("CLOUDPROXY_TEST_MFA_SECRET")
        os.environ["CLOUDPROXY_TEST_MFA_SECRET"] = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
        try:
            stdout = io.StringIO()
            with redirect_stdout(stdout):
                self.assertEqual(totp.main(["--env", "CLOUDPROXY_TEST_MFA_SECRET", "--at", "59", "--json"]), 0)
            self.assertEqual(json.loads(stdout.getvalue())["code"], "287082")
        finally:
            if previous is None:
                os.environ.pop("CLOUDPROXY_TEST_MFA_SECRET", None)
            else:
                os.environ["CLOUDPROXY_TEST_MFA_SECRET"] = previous

    def test_verify_mode_reports_invalid_codes(self):
        stdout = io.StringIO()
        with redirect_stdout(stdout):
            self.assertEqual(totp.main(["--secret", "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", "--at", "59",
                                        "--verify", "000000"]), 1)
        self.assertIn("invalid", stdout.getvalue())

    def test_missing_secret_is_reported_without_a_traceback(self):
        with self.assertRaises(SystemExit) as exit_info:
            totp.main([])
        self.assertEqual(exit_info.exception.code, 2)
