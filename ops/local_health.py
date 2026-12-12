#!/usr/bin/env python3
"""Authenticated local checks. Never contacts upstream proxies or targets."""
import base64
import json
import os
from pathlib import Path
import socket
import urllib.request

PRIMARY_CONFIG = Path("/etc/scf-tunnel-proxy/agent.json")
LEGACY_CONFIG = Path("/etc/cloudproxypool/tunnel.json")


def config_path():
    """Support both the generic installer and the historical service name."""
    override = os.environ.get("CLOUDPROXY_CONFIG")
    if override:
        return Path(override)
    if PRIMARY_CONFIG.exists():
        return PRIMARY_CONFIG
    return LEGACY_CONFIG


def address(value):
    host, port = value.rsplit(":", 1)
    host = host.strip("[]")
    if host in ("", "0.0.0.0"):
        host = "127.0.0.1"
    if host == "::":
        host = "::1"
    return host, int(port)


def settings_path(config, config_path):
    if config.get("settings_path"):
        return Path(config["settings_path"])
    if config.get("data_dir"):
        return Path(config["data_dir"]) / "settings.json"
    beside = Path(config_path).with_name("settings.json")
    if beside.exists():
        return beside
    legacy = Path("/var/lib/cloudproxypool/settings.json")
    if legacy.exists():
        return legacy
    return beside


def check(config_path):
    config = json.loads(Path(config_path).read_text())
    overlay = settings_path(config, config_path)
    if overlay.exists():
        overrides = json.loads(overlay.read_text())
        if overrides.get("user") and overrides.get("password"):
            config["user"], config["password"] = overrides["user"], overrides["password"]
    host, port = address(config["dashboard_addr"])
    url_host = "[" + host + "]" if ":" in host else host
    request = urllib.request.Request(f"http://{url_host}:{port}/api/stats")
    credentials = base64.b64encode((config["user"] + ":" + config["password"]).encode()).decode()
    request.add_header("Authorization", "Basic " + credentials)
    # HTTP_PROXY/ALL_PROXY may point back at this very service.
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    with opener.open(request, timeout=5) as response:
        stats = json.load(response)
    if not isinstance(stats.get("pool"), dict):
        raise ValueError("invalid local status")
    # Only the SOCKS5 entry should listen; 10800 HTTP/CONNECT was removed.
    with socket.create_connection(address(config["socks_addr"]), timeout=5):
        pass
    return stats

if __name__ == "__main__":
    import argparse
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--config", default=str(config_path()))
    args = parser.parse_args()
    try:
        stats = check(args.config)
        pool = stats.get("pool", {})
        print(json.dumps({"local_service": "ok", "upstream_readiness": pool.get("readiness", "unknown"),
                          "eligible_nodes": pool.get("eligible"),
                          "selectable_nodes": pool.get("selectable", pool.get("eligible")),
                          "version": stats.get("version")}))
    except Exception as error:
        raise SystemExit("Local health check failed: " + type(error).__name__)
