#!/bin/sh
# Only use your own trusted backup in a fresh Compose directory on the local Docker host.
set -eu
exec python3 - "$@" <<'PY'
from contextlib import contextmanager
import fcntl
import gzip
import json
import math
import os
from pathlib import Path
import shutil
import signal
import subprocess
import sys
import tarfile
import tempfile
from uuid import uuid4


DOCKER = ("docker", "--host", "unix:///var/run/docker.sock")
GROUPS = {
    "awg_data": ("identity", "state", "dnsdata", "proxy"),
    "web_data": ("auth", "auth-key", "certificates", "caddy_config", "restore"),
    "events_data": ("events", "traffic"),
    "warp_data": ("wgcf-state", "masque-account", "masque-cache"),
    "updater_data": (),  # Never restore an updater transaction or socket.
}
SECTIONS = {name for names in GROUPS.values() for name in names}
OPTIONAL = {"caddy_config", "masque-cache", "proxy", "restore"}
# Docker seeds directories from the image only on an empty volume.
EMPTY_DIRS = {
    "awg_data": {
        "agentrun": (0, 10001, 0o750), "metrics": (0, 10001, 0o750),
        "dnsrun": (10002, 10002, 0o750), "proxy": (0, 0, 0o755),
    },
    "web_data": {"caddy_config": (0, 0, 0o755), "restore": (10001, 10001, 0o700)},
    "events_data": {
        "eventrun": (10001, 10001, 0o700), "panel_addresses": (10001, 10001, 0o700),
        "port-run": (10001, 10001, 0o700), "logging": (10001, 10001, 0o755),
    },
    "warp_data": {"masque-cache": (0, 0, 0o700), "warp-control": (0, 0, 0o700)},
}
DIRECTORY = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
SESSION_LABEL = "org.awg-webui.restore-session"


def docker_output(*args):
    return subprocess.check_output((*DOCKER, *args), text=True).strip()


@contextmanager
def update_lock(root_fd, name):
    try:
        volume = os.open(f"awg-webui_{name}", DIRECTORY, dir_fd=root_fd)
    except FileNotFoundError:
        yield  # Fresh restores and older deployments have no updater volume.
        return
    try:
        lock = os.open("_data", DIRECTORY, dir_fd=volume)
    finally:
        os.close(volume)
    try:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError as error:
            raise ValueError("An update or panel write is in progress. Try again after it completes.") from error
        yield
    finally:
        os.close(lock)


def validated_members(archive):
    members = {}
    for member in archive:
        parts = tuple(member.name.split("/"))
        if any(part in ("", ".", "..") or "\0" in part for part in parts) or parts in members:
            raise ValueError(f"Invalid or duplicate archive path: {member.name!r}")
        if not (member.isdir() or member.type in (tarfile.REGTYPE, tarfile.AREGTYPE)) or member.issparse():
            raise ValueError(f"Unsupported archive entry: {member.name!r}")
        if member.size < 0 or (member.isdir() and member.size != 0):
            raise ValueError(f"Invalid archive entry size: {member.name!r}")
        if not (0 <= member.uid < 2**32 - 1 and 0 <= member.gid < 2**32 - 1
                and 0 <= member.mode <= 0o7777 and math.isfinite(member.mtime)):
            raise ValueError(f"Invalid ownership, permissions or timestamp: {member.name!r}")
        if parts == (".env",):
            if not member.isfile():
                raise ValueError("The archived .env must be a regular file")
        elif parts[0] not in SECTIONS or (len(parts) == 1 and not member.isdir()):
            raise ValueError(f"Unexpected archive path: {member.name!r}")
        if parts == ("restore", ".restore-in-progress"):
            raise ValueError("The backup contains an interrupted configuration restore")
        members[parts] = member
    for parts in members:
        if len(parts) > 1:
            parent = members.get(parts[:-1])
            if parent is None or not parent.isdir():
                raise ValueError(f"Missing parent directory for {'/'.join(parts)!r}")
    for section in SECTIONS - OPTIONAL:
        if (section,) not in members:
            raise ValueError(f"Missing volume in the backup: {section}")
    required = (".env", "identity/defaults.json", "state/peers.db", "auth/admin.json", "dnsdata/config.json")
    for name in required:
        member = members.get(tuple(name.split("/")))
        if member is None or not member.isfile():
            raise ValueError(f"Missing regular file in the backup: {name}")
    return members


def create_volume(volume, root, session):
    name = f"awg-webui_{volume}"
    docker_output(
        "volume", "create", "--driver", "local", "--label", "com.docker.compose.project=awg-webui",
        "--label", f"com.docker.compose.volume={volume}", "--label", f"{SESSION_LABEL}={session}", name,
    )
    data = json.loads(docker_output("volume", "inspect", name))[0]
    if (data.get("Labels") or {}).get(SESSION_LABEL) != session:
        raise ValueError(f"Existing volume {name}. Refusing to overwrite")
    if data["Driver"] != "local" or data["Scope"] != "local" or data.get("Options"):
        raise ValueError(f"Expected a local Docker volume without driver options: {name}")
    path = Path(data["Mountpoint"]).resolve(strict=True)
    if path != root / name / "_data" or not path.is_dir():
        raise ValueError(f"Volume is not accessible at its local Docker mountpoint: {name}")
    if docker_output("ps", "-q", "--filter", f"volume={name}"):
        raise ValueError(f"Expected an unused Docker volume: {name}")
    return path


@contextmanager
def directory_at(root_fd, parts):
    fd = os.dup(root_fd)
    try:
        for part in parts:
            child = os.open(part, DIRECTORY, dir_fd=fd)
            os.close(fd)
            fd = child
        yield fd
    finally:
        os.close(fd)


def restore_metadata(fd, member):
    os.fchown(fd, member.uid, member.gid)
    os.fchmod(fd, member.mode)
    os.utime(fd, (member.mtime, member.mtime))


def restore_volume(archive, members, root_fd):
    folders = sorted(((parts, member) for parts, member in members if member.isdir()), key=lambda pair: len(pair[0]))
    for parts, _member in folders:
        with directory_at(root_fd, parts[:-1]) as directory:
            os.mkdir(parts[-1], mode=0o700, dir_fd=directory)
    for parts, member in members:
        if member.isfile():
            with directory_at(root_fd, parts[:-1]) as directory:
                flags = os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW
                file_fd = os.open(parts[-1], flags, mode=0o600, dir_fd=directory)
                with os.fdopen(file_fd, "wb") as destination, archive.extractfile(member) as source:
                    shutil.copyfileobj(source, destination)
                    destination.flush()
                    restore_metadata(file_fd, member)
                    os.fsync(file_fd)
    for parts, member in reversed(folders):
        with directory_at(root_fd, parts) as directory:
            restore_metadata(directory, member)
            os.fsync(directory)


def finish_group(volume, volume_fd, members):
    for name, (uid, gid, mode) in EMPTY_DIRS.get(volume, {}).items():
        if (name,) in members:
            continue
        os.mkdir(name, mode=0o700, dir_fd=volume_fd)
        with directory_at(volume_fd, (name,)) as directory:
            os.fchown(directory, uid, gid)
            os.fchmod(directory, mode)
            os.fsync(directory)
    os.fchown(volume_fd, 0, 0)
    os.fchmod(volume_fd, 0o755)
    os.fsync(volume_fd)


def restore(source, root, root_fd):
    declared = set(docker_output("compose", "-p", "awg-webui", "config", "--volumes").splitlines())
    if declared != set(GROUPS):
        raise ValueError("Restore requires the five-volume AWG WebUI Compose file")
    existing = set(docker_output("volume", "ls", "--format", "{{.Name}}").splitlines())
    if conflicts := {name for name in existing if name.startswith("awg-webui_")}:
        raise ValueError(f"Existing volumes. Refusing to overwrite: {', '.join(sorted(conflicts))}")
    with gzip.open(source, "rb") as compressed, tarfile.open(fileobj=compressed, mode="r:") as archive:
        members = validated_members(archive)
        while compressed.read(1024 * 1024):
            pass  # Read the gzip trailer and verify the checksum before creating volumes.
        with tempfile.NamedTemporaryFile(dir=".", prefix=".env.restore.") as staged_env:
            with archive.extractfile(members[(".env",)]) as env:
                shutil.copyfileobj(env, staged_env)
            staged_env.flush()
            os.fsync(staged_env.fileno())
            session = uuid4().hex
            try:
                for volume, sections in GROUPS.items():
                    path = create_volume(volume, root, session)
                    entries = [(parts, member) for parts, member in members.items() if parts[0] in sections]
                    with directory_at(root_fd, path.relative_to(root).parts) as volume_fd:
                        if os.listdir(volume_fd):
                            raise ValueError(f"Expected an empty Docker volume: awg-webui_{volume}")
                        restore_volume(archive, entries, volume_fd)
                        finish_group(volume, volume_fd, members)
                os.link(staged_env.name, ".env", follow_symlinks=False)
            except Exception:
                print("Any volumes created during this attempt have been left in place for inspection.", file=sys.stderr)
                raise


def interrupt(signum, _frame):
    raise InterruptedError(f"Interrupted by signal {signum}")


if len(sys.argv) != 2:
    sys.exit("usage: sudo sh scripts/restore.sh /safe/backup.tar.gz")
if sys.platform != "linux" or os.geteuid() != 0:
    sys.exit("Run as root on the local Linux Docker host")
if not Path("docker-compose.yaml").is_file() or os.path.lexists(".env"):
    sys.exit("Use a fresh Compose directory without .env")
os.umask(0o077)
for operation_signal in (signal.SIGHUP, signal.SIGINT, signal.SIGTERM):
    signal.signal(operation_signal, interrupt)
try:
    volume_root = Path(docker_output("info", "--format", "{{.DockerRootDir}}")).resolve(strict=True) / "volumes"
    lock = os.open(volume_root, DIRECTORY)
    try:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        with update_lock(lock, "update-run"), update_lock(lock, "updater_data"):
            restore(Path(sys.argv[1]), volume_root, lock)
    finally:
        os.close(lock)
except BlockingIOError:
    sys.exit("Another cold backup or restore is running")
except (OSError, EOFError, ValueError, subprocess.CalledProcessError, tarfile.TarError) as error:
    sys.exit(f"Restore failed: {error}")
print("Restored. Check .env and run sudo docker compose up -d.")
PY
