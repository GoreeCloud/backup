"""Disposable Linux tmpfs fixture only; never connects to an existing repository."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import secrets
import subprocess
import tempfile

PIN = "e306c3d48b47756912928738241baffe68d1a8a16ab804ab3fbabd725a61df7f"
REVISION = "72ec08fd8edb86c67ed27099bf1b955e1f308ffa"

def drill(binary: Path):
    binary = binary.resolve(strict=True)
    with binary.open("rb") as stream:
        digest = hashlib.file_digest(stream, "sha256").hexdigest()
    if digest != PIN:
        raise RuntimeError("unqualified Kopia binary")
    if subprocess.check_output(["findmnt", "-n", "-T", "/dev/shm", "-o", "FSTYPE"], text=True).strip() != "tmpfs":
        raise RuntimeError("RAM-backed fixture required")
    with tempfile.TemporaryDirectory(prefix="gc-backup-drill-", dir="/dev/shm") as d:
        root = Path(d)
        for name in ("home", "cache", "source", "repository", "config", "recovery-home", "recovery-cache"):
            (root / name).mkdir(mode=0o700)
        files = {"plain.txt": b"synthetic backup fixture\n", "nested/binary.dat": bytes(range(256))*16, "empty": b""}
        for name, content in files.items():
            p = root / "source" / name
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_bytes(content)
        password = secrets.token_urlsafe(32)
        def run(*args, recovery=False, password_override=None, check=True):
            home = root / ("recovery-home" if recovery else "home")
            config = home / "repository.config"
            env = {"PATH": "/usr/bin:/bin", "HOME": str(home), "XDG_CONFIG_HOME": str(home),
                   "XDG_CACHE_HOME": str(home), "TMPDIR": str(root),
                   "KOPIA_PASSWORD": password if password_override is None else password_override}
            result = subprocess.run([str(binary), "--config-file="+str(config),
                                     "--no-use-keyring", "--disable-file-logging", *args],
                                    cwd=root, env=env, text=True, capture_output=True, timeout=90)
            if check and result.returncode:
                raise RuntimeError(f"Kopia {args[:2]} failed: exit {result.returncode}; {result.stderr[-1000:]}")
            return result
        version = run("--version").stdout
        if REVISION not in version:
            raise RuntimeError("revision mismatch")
        run("repository", "create", "filesystem", "--path="+str(root/"repository"),
            "--no-persist-credentials", "--cache-directory="+str(root/"cache"))
        run("snapshot", "create", str(root/"source"), "--fail-fast", "--parallel=1")
        snapshots = json.loads(run("snapshot", "list", "--all", "--json").stdout)
        if len(snapshots) != 1:
            raise RuntimeError("expected exactly one snapshot")
        snap = snapshots[0]
        if snap.get("incompleteReason"):
            raise RuntimeError("incomplete snapshot")
        object_id = snap["rootEntry"]["obj"]
        run("snapshot", "verify", "--directory-id="+object_id, "--verify-files-percent=100", "--parallel=1", "--file-parallelism=1")
        # Use a fresh configuration and cache; no source-side credential store.
        denied = run("repository", "connect", "filesystem", "--path="+str(root/"repository"),
                     "--readonly", "--no-persist-credentials", "--cache-directory="+str(root/"recovery-cache"),
                     recovery=True, password_override=secrets.token_urlsafe(32), check=False)
        if denied.returncode == 0:
            raise RuntimeError("incorrect password unexpectedly accepted")
        run("repository", "connect", "filesystem", "--path="+str(root/"repository"),
            "--readonly", "--no-persist-credentials", "--cache-directory="+str(root/"recovery-cache"), recovery=True)
        dest = root/"restored"
        run("snapshot", "restore", object_id, str(dest), "--no-overwrite-files", "--no-overwrite-directories",
            "--no-overwrite-symlinks", "--parallel=1", recovery=True)
        actual = {str(p.relative_to(dest)): p.read_bytes() for p in dest.rglob("*") if p.is_file()}
        if actual != files:
            raise RuntimeError("restore mismatch")
        return {"snapshot_count": 1, "verified_files": len(actual),
                "verified_bytes": sum(map(len, actual.values())), "wrong_password_rejected": True,
                "separate_readonly_recovery_config": True, "storage": "tmpfs", "revision": REVISION}

if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", type=Path)
    args = parser.parse_args()
    print(json.dumps(drill(args.binary), sort_keys=True))
