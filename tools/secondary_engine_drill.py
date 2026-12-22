"""Synthetic-only Restic and Rclone Linux qualification; no existing data paths."""
import argparse
import hashlib
import json
import pathlib
import secrets
import shutil
import subprocess
import tempfile

PINS = {
    "restic": "c109579d3a1a4d26094bef5400ac5645fceb1043414c05f51b8fb48272001c72",
    "rclone": "61cf690cecc327eb3d9cfa0fcb2555f1a068c580ab59ae2bbd87f15ddd9c2192",
}

def digest(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()

def drill(engine, binary):
    binary = binary.resolve(strict=True)
    if digest(binary) != PINS[engine]:
        raise RuntimeError("unqualified executable")
    if subprocess.check_output(["/usr/bin/findmnt", "-n", "-T", "/dev/shm", "-o", "FSTYPE"], text=True).strip() != "tmpfs":
        raise RuntimeError("RAM-backed fixture required")
    with tempfile.TemporaryDirectory(prefix="gc-secondary-drill-", dir="/dev/shm") as d:
        root = pathlib.Path(d)
        staged = root / engine
        shutil.copyfile(binary, staged)
        staged.chmod(0o700)
        if digest(staged) != PINS[engine]:
            raise RuntimeError("staged executable mismatch")
        for name in ("home", "cache", "source", "recovery-home", "recovery-cache", "destination"):
            (root / name).mkdir(mode=0o700)
        label = "recovery" if engine == "restic" else "transfer"
        files = {"plain.txt": f"synthetic {engine} {label}\n".encode(), "nested/binary.dat": bytes(range(256))*16, "empty": b""}
        for name, data in files.items():
            path = root / "source" / name
            path.parent.mkdir(exist_ok=True)
            path.write_bytes(data)
        password = secrets.token_urlsafe(32)
        def run(*args, recovery=False, override=None, check=True):
            home = root / ("recovery-home" if recovery else "home")
            cache = root / ("recovery-cache" if recovery else "cache")
            env = {"PATH": "/usr/bin:/bin", "HOME": str(home), "XDG_CONFIG_HOME": str(home),
                   "XDG_CACHE_HOME": str(cache), "TMPDIR": str(root)}
            if engine == "restic":
                env["RESTIC_PASSWORD"] = password if override is None else override
                options = ["--repo", str(root/"repository"), "--cache-dir", str(cache)]
            else:
                options = ["--config", str(root/"rclone.conf")]
            result = subprocess.run([str(staged), *options, *args], env=env, cwd=root/"source",
                                    capture_output=True, text=True, timeout=90)
            if check and result.returncode:
                raise RuntimeError(f"{engine} operation failed: {args[0]}")
            return result
        if engine == "restic":
            run("init")
            run("backup", ".")
            snaps = json.loads(run("snapshots", "--json").stdout)
            if len(snaps) != 1:
                raise RuntimeError("unexpected snapshot count")
            run("check", "--read-data")
            if run("snapshots", recovery=True, override=secrets.token_urlsafe(32), check=False).returncode == 0:
                raise RuntimeError("incorrect password accepted")
            dest = root/"restored"
            run("restore", snaps[0]["id"], "--target", str(dest), recovery=True)
            evidence = {"full_data_check": True, "wrong_password_rejected": True, "separate_recovery_cache": True}
        else:
            dest = root/"destination"
            run("copy", str(root/"source"), str(dest))
            run("check", str(root/"source"), str(dest), "--download")
            evidence = {"download_check": True}
        actual = {}
        for path in dest.rglob("*"):
            if path.is_symlink() or (not path.is_file() and not path.is_dir()):
                raise RuntimeError("unexpected destination entry")
            if path.is_file():
                actual[str(path.relative_to(dest))] = path.read_bytes()
        if actual != files:
            raise RuntimeError("restored or copied files differ")
        if engine == "rclone":
            (dest/"plain.txt").write_bytes(b"synthetic mismatch")
            if run("check", str(root/"source"), str(dest), "--download", check=False).returncode == 0:
                raise RuntimeError("modified destination accepted")
            evidence["modified_destination_rejected"] = True
        return {"engine": engine, "files": len(actual), "bytes": sum(map(len, actual.values())), **evidence}

if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("engine", choices=sorted(PINS))
    parser.add_argument("binary", type=pathlib.Path)
    args = parser.parse_args()
    print(json.dumps(drill(args.engine, args.binary), sort_keys=True))
