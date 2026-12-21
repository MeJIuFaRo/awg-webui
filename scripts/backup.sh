#!/bin/sh
# Cold backup from the Compose directory on the local Docker host.
set -eu
exec python3 - "$@" <<'PY'
from contextlib import contextmanager
import fcntl
import gzip
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tarfile


DOCKER = ("docker", "--host", "unix:///var/run/docker.sock")
COMPOSE = (*DOCKER, "compose", "-p", "awg-webui")
# Archive logical sections, never entire grouped volumes or live sockets.
GROUPS = {
    "awg_data": ("identity", "state", "dnsdata", "proxy"),
    "web_data": ("auth", "auth-key", "certificates", "caddy_config", "restore"),
    "events_data": ("events", "traffic"),
    "warp_data": ("wgcf-state", "masque-account", "masque-cache"),
}
TWELVE = {
    **GROUPS,
    "awg_data": ("identity", "state", "dnsdata"),
    "web_data": ("auth", "auth-key", "certificates", "caddy_config"),
    "awg_control": ("proxy",),
    "restore": ("restore",),
}
SHARED = {"logging", "metrics", "port-run", "warp-control", "update-run"}
FIVE_VOLUMES = set(GROUPS) | {"updater_data"}
TWELVE_VOLUMES = set(TWELVE) | SHARED | {"events_control"}
SECTIONS = {name for names in GROUPS.values() for name in names}
LEGACY_VOLUMES = SECTIONS | SHARED | {"agentrun", "dnsrun", "eventrun", "panel_addresses"}
DIRECTORY = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW


def docker_output(*args):
    return subprocess.check_output((*DOCKER, *args), text=True).strip()


def volume_path(volume, root):
    name = f"awg-webui_{volume}"
    data = json.loads(docker_output("volume", "inspect", name))[0]
    if data["Driver"] != "local" or data["Scope"] != "local" or data.get("Options"):
        raise ValueError(f"Expected a local Docker volume without driver options: {name}")
    path = Path(data["Mountpoint"]).resolve(strict=True)
    if path != root / name / "_data" or not path.is_dir():
        raise ValueError(f"Volume is not accessible at its local Docker mountpoint: {name}")
    return path


@contextmanager
def update_lock(root_fd, name):
    try:
        volume = os.open(f"awg-webui_{name}", DIRECTORY, dir_fd=root_fd)
    except FileNotFoundError:
        yield  # Different generations use different updater volumes.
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


def regular_or_directory(member):
    if not (member.isdir() or member.isfile()):
        raise ValueError(f"Unsupported entry in volume: {member.name}")
    return member


def volume_layout():
    # Old volumes can still be present during the rollback window.
    declared = set(docker_output("compose", "-p", "awg-webui", "config", "--volumes").splitlines())
    # A replaced YAML file doesn't change the mounts of existing containers.
    # Check stopped services too, before stopping anything or creating an archive.
    ids = docker_output("ps", "-aq", "--filter", "label=com.docker.compose.project=awg-webui").split()
    if ids:
        rows = docker_output("container", "inspect", "--format", "{{json .Mounts}}", *ids)
        mounted = {m["Name"] for row in rows.splitlines() for m in (json.loads(row) or [])
                   if m["Type"] == "volume"}
        if mounted != {f"awg-webui_{key}" for key in declared}:
            raise ValueError("Container volumes differ from Compose. Use the installed layout for backup.")
    else:
        # After 'compose down' the YAML alone cannot identify the current
        # data if more than one layout has been retained for rollback.
        existing = set(docker_output("volume", "ls", "--format", "{{.Name}}").splitlines())
        known = LEGACY_VOLUMES | TWELVE_VOLUMES | FIVE_VOLUMES
        if any(f"awg-webui_{key}" in existing for key in known - declared):
            raise ValueError("Ambiguous volume layout without project containers. Check the installed Compose file.")
    if declared == FIVE_VOLUMES:
        return GROUPS
    if declared == TWELVE_VOLUMES:
        return TWELVE
    if SECTIONS - {"caddy_config", "masque-cache"} <= declared <= LEGACY_VOLUMES:
        sections = SECTIONS & declared
        existing = set(docker_output("volume", "ls", "--format", "{{.Name}}").splitlines())
        if "awg-webui_masque-cache" not in existing:
            sections.discard("masque-cache")
        return {name: (name,) for name in sorted(sections)}
    raise ValueError("Expected a 5-, 12- or 23-volume AWG WebUI volume layout")


def backup(destination, root):
    volumes = volume_layout()
    mounts = {volume: volume_path(volume, root) for volume in volumes}
    target = destination.resolve()
    if any(path == target or path in target.parents for path in mounts.values()):
        raise ValueError("Place the backup outside volumes being archived")
    paths = {}
    for volume, sections in volumes.items():
        for section in sections:
            path = mounts[volume] if section == volume else mounts[volume] / section
            if section == "masque-cache" and not os.path.lexists(path):
                continue
            if path.is_symlink() or not path.is_dir():
                raise ValueError(f"Expected a directory in volume {volume}: {section}")
            paths[section] = path

    env = Path(".env").resolve(strict=True)
    if not env.is_file():
        raise ValueError("Expected a regular .env file")
    # Compose can emit a blank line for an already stopped project.
    running = subprocess.check_output(
        (*COMPOSE, "ps", "--status", "running", "--services"), text=True
    ).split()

    with destination.open("x+b") as output:
        inode = os.fstat(output.fileno())
        verified = False
        try:
            if running:
                subprocess.run((*COMPOSE, "stop"), check=True)
            for volume in volumes:
                if docker_output("ps", "-q", "--filter", f"volume=awg-webui_{volume}"):
                    raise ValueError(f"Volume is still in use: awg-webui_{volume}")
            marker = paths["restore"] / ".restore-in-progress"
            if os.path.lexists(marker):
                raise ValueError("Configuration restore is pending. Let AWG WebUI finish recovery before taking a backup.")
            with tarfile.open(fileobj=output, mode="w:gz", compresslevel=6) as archive:
                archive.add(env, arcname=".env", filter=regular_or_directory)
                for volume, path in paths.items():
                    archive.add(path, arcname=volume, filter=regular_or_directory)
                required = {".env", "identity/defaults.json", "state/peers.db", "auth/admin.json", "dnsdata/config.json"}
                if missing := required - {member.name for member in archive.getmembers() if member.isfile()}:
                    raise ValueError(f"Missing required backup files: {', '.join(sorted(missing))}")
            output.flush()
            os.fsync(output.fileno())
            output.seek(0)
            with gzip.GzipFile(fileobj=output, mode="rb") as compressed:
                while compressed.read(1024 * 1024):
                    pass
            verified = True
            print(f"Backup verified: {destination}", flush=True)
        finally:
            try:
                if not verified and os.path.lexists(destination) and os.path.samestat(inode, destination.lstat()):
                    destination.unlink()
            finally:
                if running:
                    subprocess.run((*COMPOSE, "start", *running), check=True)


def interrupt(signum, _frame):
    raise InterruptedError(f"Interrupted by signal {signum}")


if len(sys.argv) != 2:
    sys.exit("usage: sudo sh scripts/backup.sh /safe/new.tar.gz")
if sys.platform != "linux" or os.geteuid() != 0:
    sys.exit("Run as root on the local Linux Docker host")
if not Path("docker-compose.yaml").is_file() or not Path(".env").is_file():
    sys.exit("Use the running project's Compose directory with its .env file")
os.umask(0o077)
for operation_signal in (signal.SIGHUP, signal.SIGINT, signal.SIGTERM):
    signal.signal(operation_signal, interrupt)
try:
    volume_root = Path(docker_output("info", "--format", "{{.DockerRootDir}}")).resolve(strict=True) / "volumes"
    lock = os.open(volume_root, DIRECTORY)
    try:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        # Keep the transaction lock through the restart in backup's finally block.
        with update_lock(lock, "update-run"), update_lock(lock, "updater_data"):
            backup(Path(sys.argv[1]), volume_root)
    finally:
        os.close(lock)
except BlockingIOError:
    sys.exit("Another cold backup or restore is running")
except (OSError, EOFError, ValueError, subprocess.CalledProcessError, tarfile.TarError) as error:
    sys.exit(f"Backup failed: {error}")
PY
