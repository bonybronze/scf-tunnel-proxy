import importlib.util
import io
import json
import os
from pathlib import Path
import tempfile
import unittest
from unittest import mock

SPEC = importlib.util.spec_from_file_location("edgeone_refresh", Path(__file__).with_name("edgeone_refresh.py"))
module = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(module)


class RefreshTests(unittest.TestCase):
    def test_refresh_uses_official_action_and_validates_cookie(self):
        response = io.BytesIO(json.dumps({"Code": 0, "Data": {"Response": {"Token": "new_preview_token", "Timestamp": 1796000000}}}).encode())
        with mock.patch.object(module.urllib.request, "urlopen", return_value=response) as call:
            cookie = module.refresh("project.example.org", "private-api-token")
        request = call.call_args.args[0]
        self.assertEqual(json.loads(request.data), {"Action": "DescribePagesEncipherToken", "Text": "project.example.org"})
        self.assertEqual(cookie, "eo_token=new_preview_token; eo_time=1796000000")

    def test_invalid_token_never_becomes_a_cookie(self):
        response = io.BytesIO(json.dumps({"Code": 0, "Data": {"Response": {"Token": "bad\r\nvalue", "Timestamp": 1796000000}}}).encode())
        with mock.patch.object(module.urllib.request, "urlopen", return_value=response):
            with self.assertRaises(RuntimeError):
                module.refresh("project.example.org", "private-api-token")

    def test_cookie_write_is_atomic(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "cookie"
            module.write_cookie(path, "eo_token=one; eo_time=1")
            module.write_cookie(path, "eo_token=two; eo_time=2")
            self.assertEqual(path.read_text(), "eo_token=two; eo_time=2\n")
            self.assertFalse(Path(str(path) + ".new").exists())


if __name__ == "__main__":
    unittest.main()
