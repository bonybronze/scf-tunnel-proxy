import importlib.util
import json
from pathlib import Path
import tempfile
import unittest

SPEC=importlib.util.spec_from_file_location("configure",Path(__file__).with_name("configure.py"))
configure=importlib.util.module_from_spec(SPEC);SPEC.loader.exec_module(configure)

class ConfigureTests(unittest.TestCase):
    def test_private_config_without_overwrite(self):
        with tempfile.TemporaryDirectory() as directory:
            path=Path(directory)/"agent.json"
            configure.create_config(path,"user","test-password","ops@example.com","fofa-key")
            config=json.loads(path.read_text())
            self.assertEqual(config["socks_addr"],"0.0.0.0:10801")
            self.assertNotIn("http_addr",config)
            self.assertNotIn("nodes",config)
            self.assertEqual(config["user"],"user")
            self.assertEqual(config["fofa"]["email"],"ops@example.com")
            self.assertTrue(config["fofa"]["enabled"])
            self.assertEqual(config["pool"]["min_healthy"],100)
            self.assertEqual(config["health"]["canaries"][0],"www.cloudflare.com:443")
            self.assertEqual(path.stat().st_mode&0o777,0o600)
            before=path.read_bytes()
            with self.assertRaises(FileExistsError):
                configure.create_config(path,"other","test-password")
            self.assertEqual(path.read_bytes(),before)

    def test_fofa_credentials_are_optional_and_must_be_paired(self):
        with tempfile.TemporaryDirectory() as directory:
            path=Path(directory)/"agent.json"
            configure.create_config(path,"user","test-password")
            config=json.loads(path.read_text())
            self.assertFalse(config["fofa"]["enabled"])
            self.assertEqual(config["fofa"]["email"],"")
            path.unlink()
            for email,key in [("ops@example.com",""),("","fofa-key")]:
                with self.assertRaises(ValueError):
                    configure.create_config(path,"user","test-password",email,key)
                self.assertFalse(path.exists())

    def test_rejects_unsafe_credentials(self):
        with tempfile.TemporaryDirectory() as directory:
            path=Path(directory)/"agent.json"
            for user,password in [("bad:user","test-password"),("user","short"),("user","x"*256)]:
                with self.assertRaises(ValueError):
                    configure.create_config(path,user,password)
                self.assertFalse(path.exists())
            with self.assertRaises(ValueError):
                configure.create_config(path,"user","test-password","bad\nemail","key")
            self.assertFalse(path.exists())

if __name__ == "__main__":
    unittest.main()
