#!/usr/bin/env python3
"""Copy a stopped 23-volume installation into six new volumes. Never modify the originals."""
from contextlib import contextmanager
import fcntl
import hashlib
import json
import os
from pathlib import Path
import shutil
import stat
import subprocess
import sys
from uuid import uuid4


PROJECT = "awg-webui"
GROUPS = {
    "awg_data": ("identity", "state", "dnsdata"),
    "web_data": ("auth", "auth-key", "certificates", "caddy_config"),
    "events_data": ("events", "traffic"),
    "warp_data": ("wgcf-state", "masque-account", "masque-cache"),
    "awg_control": ("agentrun", "dnsrun", "proxy"),
    "events_control": ("eventrun", "panel_addresses"),
}
SHARED = {"logging", "metrics", "port-run", "warp-control", "update-run", "restore"}
LEGACY = {name for group in GROUPS.values() for name in group} | SHARED
SOCKETS = {"agentrun": "control.sock", "dnsrun": "control.sock", "eventrun": "api.sock"}
SESSION_LABEL = "org.awg-webui.migration-session"


def docker(*args):
    return subprocess.check_output(("docker", "--host", "unix:///var/run/docker.sock", *args),
                                   text=True).strip()


@contextmanager
def locked(directory):
    fd = os.open(directory, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        yield
    finally:
        os.close(fd)


def volume_paths(root, names, session=None):
    paths = {}
    full_names = [f"{PROJECT}_{key}" for key in sorted(names)]
    for data in json.loads(docker("volume", "inspect", *full_names)):
        name = data["Name"]
        path = root / name / "_data"
        labels = data.get("Labels") or {}
        if (name not in full_names or data["Driver"] != "local" or data["Scope"] != "local"
                or data.get("Options") or Path(data["Mountpoint"]) != path
                or not path.is_dir() or path.resolve(strict=True) != path):
            raise ValueError(f"Expected an ordinary local Docker volume: {name}")
        if session and (labels.get(SESSION_LABEL) != session or any(path.iterdir())):
            raise ValueError(f"Refusing to overwrite {name}")
        paths[name[len(PROJECT) + 1:]] = path
    if set(paths) != set(names):
        raise ValueError("Missing Docker volumes")
    return paths


def require_stopped(names):
    # Check all Docker containers, including unrelated projects sharing a volume.
    ids = docker("ps", "-q").split()
    if ids:
        mounts = docker("inspect", "--format", "{{json .Mounts}}", *ids)
        forbidden = {f"{PROJECT}_{n}" for n in names}
        for line in mounts.splitlines():
            for mount in json.loads(line) or []:
                if mount.get("Name") in forbidden:
                    raise ValueError(f"Stop all users of {mount['Name']} before migration")


def manifest(directory, section):
    result = {}
    for path in (directory, *directory.rglob("*")):
        relative = path.relative_to(directory)
        meta = path.lstat()
        digest = None
        if stat.S_ISREG(meta.st_mode):
            sha = hashlib.sha256()
            with path.open("rb") as source:
                for block in iter(lambda: source.read(1024 * 1024), b""):
                    sha.update(block)
            digest = sha.digest()
        elif stat.S_ISSOCK(meta.st_mode) and str(relative) == SOCKETS.get(section):
            continue
        elif not stat.S_ISDIR(meta.st_mode):
            raise ValueError(f"Unsupported entry in {section}: {relative}")
        result[relative] = (meta.st_uid, meta.st_gid, meta.st_mode, digest)
    return result


def copy_section(source, target, section, expected):
    def skip_socket(directory, files):
        if Path(directory) == source and section in SOCKETS and (source / SOCKETS[section]).is_socket():
            return [SOCKETS[section]]
        return []

    shutil.copytree(source, target, symlinks=True, ignore=skip_socket)
    # copytree preserves timestamps and modes, but not numeric ownership.
    for path, (uid, gid, mode, _) in expected.items():
        os.chown(target / path, uid, gid, follow_symlinks=False)
        os.chmod(target / path, stat.S_IMODE(mode), follow_symlinks=False)
    if manifest(target, section) != expected or manifest(source, section) != expected:
        raise ValueError(f"Source changed or verification failed: {section}")


def migrate(root):
    declared = set(docker("compose", "-p", PROJECT, "config", "--volumes").splitlines())
    if declared != LEGACY:
        raise ValueError("Run from the original 23-volume Compose directory before replacing the YAML")
    existing = set(docker("volume", "ls", "--format", "{{.Name}}").splitlines())
    if any(f"{PROJECT}_{key}" in existing for key in GROUPS):
        raise ValueError("A destination volume already exists. Refusing to overwrite it")
    old = volume_paths(root, LEGACY)
    with locked(old["update-run"]):
        require_stopped(LEGACY)
        if os.path.lexists(old["restore"] / ".restore-in-progress"):
            raise ValueError("Complete the pending panel restore first")
        for section, file in (("identity", "defaults.json"), ("state", "peers.db"),
                              ("auth", "admin.json"), ("dnsdata", "config.json")):
            if not (old[section] / file).is_file():
                raise ValueError(f"Missing required file: {section}/{file}")
        before = {key: manifest(old[key], key) for key in LEGACY - SHARED}
        size = sum((old[key] / file).stat().st_size for key, entries in before.items()
                   for file, (_, _, _, digest) in entries.items() if digest is not None)
        if shutil.disk_usage(root).free < size + 64 * 1024 * 1024:
            raise ValueError("Not enough free space for a verified copy")
        session = uuid4().hex
        for group in GROUPS:
            docker("volume", "create", "--driver", "local", "--label", f"com.docker.compose.project={PROJECT}",
                   "--label", f"com.docker.compose.volume={group}", "--label", f"{SESSION_LABEL}={session}",
                   f"{PROJECT}_{group}")
        new = volume_paths(root, GROUPS, session)
        require_stopped(LEGACY | GROUPS.keys())
        for group, sections in GROUPS.items():
            new[group].chmod(0o755)
            for key in sections:
                copy_section(old[key], new[group] / key, key, before[key])
            print(f"Verified {group}: {', '.join(sections)}", flush=True)
        require_stopped(LEGACY | GROUPS.keys())
        os.sync()


if __name__ == "__main__":
    if len(sys.argv) != 1 or sys.platform != "linux" or os.geteuid() != 0:
        sys.exit("Run sudo python3 scripts/migrate_volumes.py on the local Linux Docker host")
    if not Path(".env").is_file() or not Path("docker-compose.yaml").is_file():
        sys.exit("Use the existing Compose directory with its .env file")
    os.umask(0o077)
    try:
        root = Path(docker("info", "--format", "{{.DockerRootDir}}")).resolve(strict=True) / "volumes"
        with locked(root):
            migrate(root)
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        sys.exit(f"Migration stopped: {error}. Original volumes retained. Do not switch Compose files.")
    print("Verified 17 directories. Install the new Compose file and start the services. Old volumes retained.")
