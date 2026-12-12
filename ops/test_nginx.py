#!/usr/bin/env python3
"""Static safety checks for the optional Nginx gateway template."""
import unittest
from pathlib import Path


class NginxTemplateTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.template = (Path(__file__).parent / "nginx-cloudproxypool.conf.example").read_text()

    def test_gateway_auth_and_loopback_backend(self):
        self.assertIn("auth_basic_user_file /etc/nginx/cloudproxypool.htpasswd;", self.template)
        self.assertIn("proxy_pass http://127.0.0.1:8082;", self.template)
        self.assertNotIn("proxy_pass http://0.0.0.0", self.template)
        self.assertNotIn("proxy_pass http://192.168.", self.template)

    def test_credentials_are_not_forwarded_or_committed(self):
        self.assertIn('proxy_set_header Authorization "";', self.template)
        self.assertIn("proxy_set_header Host $http_host;", self.template)
        self.assertNotIn("CONSOLE_PASSWORD", self.template)
        self.assertNotIn("Dbapp@", self.template)

    def test_login_rate_limit_is_bounded(self):
        self.assertIn("rate=10r/m", self.template)
        self.assertIn("burst=10 nodelay", self.template)
        self.assertIn("client_max_body_size 16k", self.template)


if __name__ == "__main__":
    unittest.main()
