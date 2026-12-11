#!/usr/bin/env python3
"""Restart only an unhealthy local entry; upstream outages must not cause restart loops."""
import json
import os
from pathlib import Path
import subprocess
from local_health import check, config_path, settings_path


def state_path(config_path):
    override = os.environ.get("CLOUDPROXY_WATCHDOG_STATE")
    if override:
        return Path(override)
    try:
        config = json.loads(Path(config_path).read_text())
    except (OSError, ValueError):
        config = {}
    return settings_path(config, config_path).parent / "watchdog-failures"


def service_name():
    override = os.environ.get("CLOUDPROXY_SERVICE")
    if override:
        return override
    if Path("/etc/systemd/system/cloudproxypool.service").exists() and not Path("/etc/systemd/system/scf-tunnel-proxy.service").exists():
        return "cloudproxypool"
    return "scf-tunnel-proxy"


CONFIG = config_path()
STATE = state_path(CONFIG)
SERVICE = service_name()


def main():
    try:
        check(CONFIG)
    except Exception as error:
        try:
            previous = max(0, int(STATE.read_text().strip()))
        except (OSError, ValueError):
            previous = 0
        count = min(previous + 1, 2)
        STATE.write_text(str(count))
        print("local_health_failure", count, type(error).__name__)
        if count >= 2:
            subprocess.run(["systemctl", "restart", SERVICE], check=True)
            STATE.write_text("0")
    else:
        STATE.write_text("0")

if __name__ == "__main__":
    main()
