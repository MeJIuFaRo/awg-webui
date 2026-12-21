"""Local control socket and isolated worker for AWG WebUI updates."""
from contextlib import contextmanager
import json
import os
from pathlib import Path, PurePosixPath
import re
import socket
import stat
import struct
import subprocess
import sys

if __package__:
    from . import panel_updater as engine
else:
    sys.path.insert(0, str(Path(__file__).resolve().parent))
    import panel_updater as engine


CONTROL = engine.RUN / "control.sock"
HANDOFF = engine.RUN / "worker.sock"
DOCKER = "/var/run/docker.sock"
LOGGER = "/run/awg-logging"
BUSY = b'{"accepted":false,"error":"busy"}'
MANUAL = b'{"accepted":false,"error":"manual"}'
INVALID = b'{"accepted":false,"error":"invalid"}'
ACCEPTED = b'{"accepted":true}'


def peer_uid(conn):
    return struct.unpack("3i", conn.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, 12))[1]


@contextmanager
def listener(path, mode):
    # Only the updater has a writable mount. Never unlink another file type.
    if path.is_socket():
        path.unlink()
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as server:
        server.bind(str(path))
        path.chmod(mode)
        server.listen(4)
        try:
            yield server
        finally:
            path.unlink(missing_ok=True)


def worker_args(container):
    """Derive every Docker argument from our own container, never the web request."""
    labels = container["Config"]["Labels"]
    project = engine.PROJECT
    image = container["Image"]
    if (not re.fullmatch(r"[a-z0-9][a-z0-9_-]*", project) or
            labels.get("com.docker.compose.project") != project or
            labels.get("com.docker.compose.service") != "updater" or
            not re.fullmatch(engine.DIGEST, image)):
        raise ValueError
    mounts = {m["Destination"]: m for m in container["Mounts"]}
    source = mounts[engine.COMPOSE.as_posix()]
    if source["Type"] != "bind" or source["RW"]:
        raise ValueError
    path = engine.installation_file(source["Source"])
    run = engine.RUN.as_posix()
    state = project + "_updater_data"
    events = project + "_events_data"
    engine.verify_volumes(container, {run: (state, False, ""), LOGGER: (events, True, "logging")})
    args = ["run", "--rm", "--detach", "--pull=never", "--name", project + "-updater-job",
            # A private 0600 .env may belong to the operator instead of root.
            # Both host files are read-only and the worker has no host directory mount.
            "--read-only", "--cap-drop=ALL", "--cap-add=DAC_READ_SEARCH", "--security-opt=no-new-privileges",
            "--user=0:10001", "--tmpfs=/tmp:rw,noexec,nosuid,size=32m", "--pids-limit=128",
            "--env", "AWG_COMPOSE_PROJECT=" + project, "--env", "AWG_INSTALL_FILE=" + path,
            "--mount", f"type=bind,src={DOCKER},dst={DOCKER}",
            "--mount", f"type=bind,src={path},dst={engine.COMPOSE.as_posix()},readonly",
            "--mount", f"type=bind,src={PurePosixPath(path).with_name('.env')},dst={engine.ENV.as_posix()},readonly",
            "--mount", f"type=volume,src={state},dst={run},volume-nocopy",
            "--mount", f"type=volume,src={events},dst={LOGGER},volume-subpath=logging,volume-nocopy,readonly"]
    address = container["HostConfig"]["LogConfig"]["Config"].get("syslog-address", "")
    if not re.fullmatch(r"udp://127\.0\.0\.1:[0-9]{1,5}", address):
        raise ValueError
    args.extend(["--log-driver=syslog", "--log-opt", "syslog-address=" + address,
                 "--log-opt", "syslog-format=rfc5424micro", "--log-opt", "tag=awg-ui-updater",
                 "--log-opt", "cache-disabled=true", "--log-opt", "mode=non-blocking",
                 image, "worker"])
    return args


def dispatch(conn):
    try:
        if peer_uid(conn) != 10001:
            raise ValueError
        job = engine.request(conn)
    except (ValueError, OSError):
        engine.event("rejected")
        return engine.reply(conn, INVALID)
    try:
        me = socket.gethostname()
        if not re.fullmatch("[0-9a-f]{12}", me):
            raise ValueError
        container, = json.loads(engine.docker("container", "inspect", me, timeout=2))
        args = worker_args(container)
        with listener(HANDOFF, 0o600) as channel:
            channel.settimeout(3)
            engine.docker(*args, timeout=5)
            internal, _ = channel.accept()
            with internal:
                internal.settimeout(3)
                if peer_uid(internal) != 0:
                    raise ValueError
                internal.sendall(json.dumps(job).encode() + b"\n")
                with internal.makefile("rb") as stream:
                    response = stream.readline(100).strip()
                engine.reply(conn, response if response in (ACCEPTED, BUSY, INVALID) else INVALID)
    except engine.ManualUpdate:
        # Retrying cannot fix an older Compose layout or mismatched mounts.
        engine.event("manual")
        engine.reply(conn, MANUAL)
    except (ValueError, OSError, KeyError, subprocess.SubprocessError):
        engine.event("rejected")
        engine.reply(conn, BUSY)


def main(mode):
    os.umask(0o077)
    if mode == "worker":
        with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as conn:
            conn.settimeout(3)
            conn.connect(str(HANDOFF))
            if peer_uid(conn) != 0:
                raise ValueError
            engine.serve(conn)
        return
    if mode == "check":
        info = CONTROL.stat()
        if not stat.S_ISSOCK(info.st_mode) or info.st_gid != 10001 or stat.S_IMODE(info.st_mode) != 0o660:
            raise ValueError
        engine.docker("version", "--format", "{{.Server.Version}}", timeout=3)
        return
    if mode != "listen":
        raise ValueError
    with listener(CONTROL, 0o660) as server:
        engine.event("ready")
        while True:
            conn, _ = server.accept()
            with conn:
                dispatch(conn)


if __name__ == "__main__":
    try:
        main(sys.argv[1])
    except Exception as error:
        engine.journal("updater", error)
        engine.event("failed")
        sys.exit(1)
