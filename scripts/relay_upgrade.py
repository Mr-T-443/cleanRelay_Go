"""Linux user-owned systemd relay upgrade. Run from a separate user unit."""
import argparse
import fcntl
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import shutil
import signal
import subprocess
import tempfile
import time

UNIT = "cleanrelay.service"
LIVE = Path.home() / ".local/bin/cleanrelay"
PORT = 9494


def digest(path):
    with path.open("rb") as f:
        return hashlib.file_digest(f, "sha256").hexdigest()


def property_value(key):
    return subprocess.check_output(
        ["systemctl", "show", UNIT, "-p", key, "--value"], text=True, timeout=5
    ).strip()


def main_pid():
    return int(property_value("MainPID"))


def same_image(pid, path):
    if pid <= 1:
        return False
    try:
        return Path(f"/proc/{pid}/exe").samefile(path)
    except (FileNotFoundError, PermissionError):
        return False


def request(path, headers):
    conn = http.client.HTTPConnection("127.0.0.1", PORT, timeout=2)
    try:
        conn.request("GET", path, headers=headers)
        response = conn.getresponse()
        if response.status != 200:
            raise OSError(f"unexpected status {response.status}")
        return response.read(65536)
    finally:
        conn.close()


def healthy():
    try:
        index = request("/", {})
        key = re.search(rb'name="web2pc-admin" content="([^"]+)"', index)
        if not key:
            return False
        health = request("/api/health", {"X-Web2Pc-Admin": key[1]})
        return json.loads(health).get("status") == "ok"
    except (OSError, http.client.HTTPException, ValueError):
        return False


def wait_ready(image, timeout=32):
    deadline = time.monotonic() + timeout
    previous = None
    while time.monotonic() < deadline:
        pid = main_pid()
        if same_image(pid, image) and healthy():
            if previous == pid:
                return
            previous = pid
        else:
            previous = None
        time.sleep(1)
    raise TimeoutError("service did not stabilize")


def restart(pid, image):
    # The supervisor owns the restart. A pidfd cannot signal a reused PID.
    handle = os.pidfd_open(pid)
    try:
        if pid != main_pid() or not same_image(pid, image):
            raise RuntimeError("service identity changed")
        signal.pidfd_send_signal(handle, signal.SIGTERM)
    finally:
        os.close(handle)


def verify(candidate, expected, previous):
    if LIVE.is_symlink() or LIVE.stat().st_uid != os.getuid():
        raise RuntimeError("unexpected owner or symlink")
    if digest(LIVE) != previous or digest(candidate) != expected or previous == expected:
        raise RuntimeError("unexpected or unchanged binary")
    if property_value("Restart") != "always":
        raise RuntimeError("requires Restart=always")
    pid = main_pid()
    if not same_image(pid, LIVE) or not healthy():
        raise RuntimeError("current relay not healthy or image mismatch")
    subprocess.run([candidate, "version"], check=True, timeout=10)
    return pid


def stage_image(source, checksum, stage):
    shutil.copyfile(source, stage)
    stage.chmod(0o755)
    if digest(stage) != checksum:
        raise RuntimeError("staging checksum mismatch")
    with stage.open("rb") as f:
        os.fsync(f.fileno())


def rollback(backup, failed):
    os.replace(backup, LIVE)
    pid = main_pid()
    if same_image(pid, failed):
        try:
            restart(pid, failed)
        except ProcessLookupError:
            pass
    wait_ready(LIVE)
    print("ROLLBACK_OK", flush=True)


def upgrade(candidate, expected, previous):
    pid = verify(candidate, expected, previous)
    backup = LIVE.with_name(LIVE.name + ".rollback-" + previous[:16])
    if not backup.exists():
        os.link(LIVE, backup)
    if not backup.samefile(LIVE) or digest(backup) != previous:
        raise RuntimeError("backup mismatch")
    print("Verified rollback image", backup, flush=True)
    with tempfile.TemporaryDirectory(dir=LIVE.parent) as tmp:
        stage = Path(tmp) / "image"
        stage_image(candidate, expected, stage)
        link = Path(tmp) / "next"
        os.link(stage, link)
        if not backup.samefile(LIVE):
            raise RuntimeError("installed image changed")
        os.replace(link, LIVE)
        try:
            restart(pid, backup)
            wait_ready(LIVE)
        except BaseException:
            rollback(backup, stage)
            raise
    print("UPGRADE_OK", expected, flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("candidate", type=Path)
    parser.add_argument("sha256")
    parser.add_argument("current_sha256")
    parser.add_argument("--check", action="store_true")
    args = parser.parse_args()
    with (LIVE.parent / ".cleanrelay-upgrade.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        action = verify if args.check else upgrade
        action(args.candidate.resolve(), args.sha256, args.current_sha256)


if __name__ == "__main__":
    main()
