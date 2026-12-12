#!/usr/bin/env python3
"""Create a private entry configuration. Does not contact FOFA or any proxy."""
import argparse
import getpass
import json
import os
from pathlib import Path

DEFAULT_QUERY = 'protocol="socks5" && banner="Method:No Authentication"'


def create_config(output, user, password, fofa_email="", fofa_api_key=""):
    if not user or ":" in user or any(c in user for c in "\r\n") or len(user.encode()) > 128:
        raise ValueError("账号不能为空，不能含冒号或换行")
    if not 8 <= len(password.encode()) <= 255:
        raise ValueError("代理密码需要 8–255 字节")
    email = fofa_email.strip()
    key = fofa_api_key.strip()
    if bool(email) != bool(key):
        raise ValueError("FOFA 邮箱和 API Key 必须同时填写，或都留空后在页面配置")
    if email and (len(email) > 320 or any(c in email for c in "\r\n\x00")):
        raise ValueError("FOFA 邮箱格式无效")
    if key and (len(key) > 512 or any(c in key for c in " \t\r\n\x00")):
        raise ValueError("FOFA API Key 格式无效")
    config = {
        "settings_path": "/var/lib/scf-tunnel-proxy/settings.json",
        "socks_addr": "0.0.0.0:10801",
        "dashboard_addr": "127.0.0.1:8081",
        "user": user,
        "password": password,
        "socks5_user": user,
        "socks5_password": password,
        "nginx": {"user": "admin"},
        "max_connections": 64,
        "max_per_client": 16,
        "upstream_network": "auto",
        "target_allow": [],
        "target_deny": [],
        "target_ports": [],
        "pool": {
            "state_path": "/var/lib/scf-tunnel-proxy/pool.json",
            "max_size": 5000,
            "min_healthy": 100,
            "max_per_proxy": 4,
            "selection": "weighted",
            "client_rotation": "per_client",
        },
        "fofa": {
            "enabled": bool(email and key),
            "base_url": "https://fofa.info",
            "email": email,
            "api_key": key,
            "query": DEFAULT_QUERY,
            "page_size": 1000,
            "max_pages": 5,
            "max_results": 5000,
            "interval_minutes": 360,
            "min_refresh_minutes": 10,
            "timeout_seconds": 20,
            "max_age_days": 30,
        },
        "health": {
            "disabled": False,
            "interval_seconds": 300,
            "timeout_seconds": 8,
            "concurrency": 32,
            "canaries": ["www.cloudflare.com:443", "example.com:443"],
            "failure_threshold": 3,
            "cooldown_seconds": 600,
            "max_backoff_seconds": 21600,
            "evict_after_failures": 12,
            "evict_after_hours": 168,
        },
        "logging": {"enabled": True, "max_file_mb": 5, "backups": 2},
    }
    # Refuse existing files, including symlinks. Never print secrets or overwrite a deployment.
    with os.fdopen(os.open(output, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), "w") as file:
        json.dump(config, file, ensure_ascii=False, indent=2)
        file.write("\n")
    return config


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", type=Path, default=Path("config/agent.json"))
    parser.add_argument("--user", default="cloudproxy")
    parser.add_argument("--email", default="", help="FOFA 账号邮箱；留空可稍后在页面配置")
    args = parser.parse_args()
    if args.output.exists():
        parser.error("输出文件已存在，不会覆盖；请选择一个新文件")
    print("cloudproxy 配置向导：只生成入口认证和代理池默认值，不创建云资源。")
    password = getpass.getpass("代理及页面密码（至少 8 字节，不回显）: ")
    if password != getpass.getpass("再输入一次密码: "):
        parser.error("两次密码不一致")
    email = args.email.strip()
    key = ""
    if email:
        key = getpass.getpass("FOFA API Key（不回显）: ")
    else:
        print("未填写 FOFA 凭据；启动后在“设置 → FOFA 抓取”填写并启用。")
    try:
        create_config(args.output, args.user.strip(), password, email, key)
    except (ValueError, OSError) as error:
        parser.error(str(error))
    print(f"已生成私有配置：{args.output}（权限 600）。可继续执行安装，或用 -check 检查。")

if __name__ == "__main__":
    main()
