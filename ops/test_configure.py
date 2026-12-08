import importlib.util
import json
from pathlib import Path
import tempfile
import unittest

SPEC=importlib.util.spec_from_file_location("configure",Path(__file__).with_name("configure.py"))
configure=importlib.util.module_from_spec(SPEC);SPEC.loader.exec_module(configure)

class ConfigureTests(unittest.TestCase):
    def test_private_per_node_config_without_overwrite(self):
        with tempfile.TemporaryDirectory() as directory:
            path=Path(directory)/"agent.json"
            configure.create_config(path,"cloudflare","wss://example.org/tunnel","node-token","user","test-password",8,"cf-account-a")
            config=json.loads(path.read_text())
            self.assertNotIn("token",config)
            node=config["nodes"][0]
            self.assertEqual(node["token"],"node-token")
            self.assertEqual(node["provider"],"cloudflare")
            self.assertEqual(node["quota_group"],"cf-account-a")
            self.assertEqual(config["routing_strategy"],"quota_aware")
            self.assertEqual(path.stat().st_mode&0o777,0o600)
            before=path.read_bytes()
            with self.assertRaises(FileExistsError):
                configure.create_config(path,"cloudflare","wss://example.org/tunnel","other","user","test-password",8,"cf-account-a")
            self.assertEqual(path.read_bytes(),before)

    def test_only_cloudflare_is_accepted(self):
        with tempfile.TemporaryDirectory() as directory:
            for provider in ["tencent","edgeone","esa","volcengine","custom"]:
                path=Path(directory)/(provider+".json")
                with self.assertRaises(ValueError):
                    configure.create_config(path,provider,"wss://example.org/tunnel","node-token","user","test-password",8,"group")
                self.assertFalse(path.exists())

    def test_rejects_unsafe_url_and_group(self):
        with tempfile.TemporaryDirectory() as directory:
            path=Path(directory)/"agent.json"
            for url in ["wss://user:password@example.org/tunnel","https://example.org/tunnel","wss://example.org/tunnel?x=1"]:
                with self.assertRaises(ValueError):
                    configure.create_config(path,"cloudflare",url,"token","user","test-password",8,"group")
                self.assertFalse(path.exists())
            with self.assertRaises(ValueError):
                configure.create_config(path,"cloudflare","wss://example.org/tunnel","token","user","test-password",8,"bad\ngroup")
            self.assertFalse(path.exists())
