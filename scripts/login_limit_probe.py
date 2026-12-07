"""Verify that two API processes share failed-login state through Redis.

Start two API processes with the same MySQL and Redis and different API_PORT
values, then run this probe with their base URLs. It expects five 401s split
across the processes, a 429 with Retry-After on the sixth, and an unaffected
second account.
"""

import argparse
import sys
import time

import httpx


def require(condition: bool, message: str) -> None:
    if not condition:
        raise SystemExit(message)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--first", required=True, help="base URL of API process A")
    parser.add_argument("--second", required=True, help="base URL of API process B")
    parser.add_argument("--account", default="process-limit")
    parser.add_argument("--password", default="fixture password")
    args = parser.parse_args()

    suffix = str(int(time.time()))
    account = f"{args.account}-{suffix}"
    good = {"account": account, "password": args.password}
    bad = {"account": account, "password": "wrong password"}

    with httpx.Client(timeout=10, trust_env=False) as client:
        registered = client.post(f"{args.first}/api/v1/auth/register", json=good)
        require(registered.status_code == 201, f"register: {registered.status_code} {registered.text}")

        for attempt in range(5):
            base = args.first if attempt % 2 == 0 else args.second
            response = client.post(f"{base}/api/v1/auth/login", json=bad)
            require(response.status_code == 401, f"attempt {attempt + 1}: {response.status_code}")

        blocked = client.post(f"{args.second}/api/v1/auth/login", json=bad)
        require(blocked.status_code == 429, f"sixth attempt: {blocked.status_code} {blocked.text}")
        require(blocked.headers.get("Retry-After") == "900", "missing Retry-After")

        other = {"account": f"{args.account}-other-{suffix}", "password": args.password}
        other_register = client.post(f"{args.first}/api/v1/auth/register", json=other)
        other_login = client.post(f"{args.first}/api/v1/auth/login", json=other)
        require(other_register.status_code == 201, f"other register: {other_register.status_code}")
        require(other_login.status_code == 200, f"other login: {other_login.status_code}")

    print(f"PASS account={account} first={args.first} second={args.second} sixth=429 retry=900 other=200")
    sys.exit(0)


if __name__ == "__main__":
    main()
