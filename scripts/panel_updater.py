"""Install a verified AWG WebUI release from the independent update worker."""
from contextlib import contextmanager, suppress
from hashlib import sha256
from http.client import HTTPSConnection
import json
import os
from pathlib import Path
import re
import signal
import socket
import stat
import subprocess
import sys
import tempfile
import time


RUN = Path("/run/awg-webui-update")
COMPOSE = Path("/project/docker-compose.yaml")
ENV = Path("/project/.env")
TEMPLATE = Path(__file__).with_name("docker-compose.yaml")
PROJECT = os.environ.get("AWG_COMPOSE_PROJECT", "awg-webui")
REPO = "MeJIuFaRo/awg-webui"
ROLES = {"web": "web", "events": "web", "awg": "awg", "warp": "warp",
         "updater": "updater", "unbound": "unbound"}
SERVICES = tuple(ROLES)
IMAGES = {role: "mejiufaro/awg-webui" + ("" if role == "web" else "-" + role)
          for role in dict.fromkeys(ROLES.values())}
DIGEST = r"sha256:[0-9a-f]{64}"
NUMBER = r"(?:0|[1-9][0-9]{0,8})"


class ManualUpdate(Exception):
    """The installed stack is incompatible with an image-only upgrade."""


class TagConflict(Exception):
    """A local tag was changed outside this update."""


def version(tag):
    if not isinstance(tag, str) or not re.fullmatch(rf"v{NUMBER}\.{NUMBER}\.{NUMBER}", tag):
        raise ValueError
    return tuple(map(int, tag[1:].split(".")))


def unique_keys(pairs):
    obj = dict(pairs)
    if len(obj) != len(pairs):
        raise ValueError
    return obj


def request(connection):
    deadline = time.monotonic() + 3
    raw = b""
    while b"\n" not in raw:
        connection.settimeout(max(0, deadline - time.monotonic()))
        chunk = connection.recv(201 - len(raw))
        if not chunk or len(raw) + len(chunk) > 200:
            raise ValueError
        raw += chunk
    if raw.count(b"\n") != 1 or not raw.endswith(b"\n"):
        raise ValueError
    job = json.loads(raw.decode("utf-8"), object_pairs_hook=unique_keys)
    if not isinstance(job, dict) or set(job) != {"version", "id"}:
        raise ValueError
    version(job["version"])
    if not isinstance(job["id"], str) or not re.fullmatch("[0-9a-f]{32}", job["id"]):
        raise ValueError
    return job


def reply(connection, message):
    # No buffered output, including from Docker, may follow this one line.
    with suppress(OSError):
        connection.settimeout(1)
        connection.sendall(message + b"\n")
        connection.shutdown(socket.SHUT_WR)


def atomic_write(path, data, mode):
    fd, name = tempfile.mkstemp(dir=path.parent)
    try:
        with os.fdopen(fd, "wb") as stream:
            stream.write(data)
            stream.flush()
            os.fsync(stream.fileno())
        os.chmod(name, mode)
        os.replace(name, path)
    finally:
        Path(name).unlink(missing_ok=True)


def status(job, phase, percent=100):
    job.update(phase=phase, percent=percent)
    data = json.dumps(job).encode() + b"\n"
    atomic_write(RUN / "status.json", data, 0o644)
    event(phase)


def event(phase):
    level = {"failed": "ERROR", "manual": "WARNING", "rollback": "WARNING",
             "rolled_back": "WARNING", "rejected": "WARNING", "queued": "DEBUG"}.get(phase, "INFO")
    try:
        levels = json.loads(Path("/run/awg-logging/levels.json").read_bytes())["levels"]
    except (OSError, ValueError, TypeError, KeyError):
        levels = ["ERROR", "WARNING"]
    if isinstance(levels, list) and level in levels:
        print(f"{level} Update phase={phase}", flush=True)


def journal(stage, error):
    # Local diagnostics contain only the operation and exception class.
    # Never include arguments, process output, paths, credentials or job IDs.
    with suppress(OSError):
        print(f"stage={stage} error={type(error).__name__}", file=sys.stderr, flush=True)


def docker(*args, data=b"", timeout=20):
    command = ["/usr/local/bin/docker", "--host", "unix:///var/run/docker.sock", *args]
    with subprocess.Popen(command, start_new_session=True, stdin=subprocess.PIPE,
                          stdout=subprocess.PIPE, stderr=subprocess.DEVNULL) as process:
        try:
            output, _ = process.communicate(data, timeout=timeout)
        except subprocess.TimeoutExpired:
            # Compose is a child plugin. Do not leave it applying changes
            # while the next command is already attempting a rollback.
            with suppress(ProcessLookupError):
                os.killpg(process.pid, signal.SIGKILL)
            raise
        if process.returncode:
            raise subprocess.CalledProcessError(process.returncode, command)
    return output.decode().strip()


def compose(*args, **kwargs):
    # Never execute YAML downloaded from GitHub or mounted from the host.
    return docker("compose", "-p", PROJECT, "--env-file", str(SNAPSHOT),
                  "-f", str(TEMPLATE), *args, **kwargs)


SNAPSHOT = Path("/tmp/awg.env")


def check_paths():
    for path in (COMPOSE, ENV):
        info = path.lstat()
        if not stat.S_ISREG(info.st_mode) or info.st_size > 512 * 1024:
            raise ManualUpdate
    if not re.fullmatch(r"[a-z0-9][a-z0-9_-]*", PROJECT):
        raise ManualUpdate


@contextmanager
def locked_directory(path):
    import fcntl
    fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        yield
    finally:
        os.close(fd)


@contextmanager
def locks():
    # Shared with the panel, cold backup and restore, even during self-update.
    with locked_directory(RUN):
        yield


def fetch(host, path):
    # Direct HTTPS only. Never follow redirects or pass credentials.
    client = HTTPSConnection(host, timeout=12)
    try:
        client.request("GET", path, headers={"User-Agent": "awg-webui-updater"})
        response = client.getresponse()
        limit = 512 * 1024
        data = response.read(limit + 1)
        if response.status != 200 or len(data) > limit:
            raise ValueError
        return data
    finally:
        client.close()


def release(tag, current):
    if version(tag) <= version(current):
        raise ValueError
    latest = json.loads(fetch("api.github.com", f"/repos/{REPO}/releases/latest"),
                        object_pairs_hook=unique_keys)
    if latest["tag_name"] != tag or latest["draft"] is not False or latest["prerelease"] is not False:
        raise ValueError
    base = f"/{REPO}/{tag}/"
    manifest = json.loads(fetch("raw.githubusercontent.com", base + "deploy/release.json"),
                          object_pairs_hook=unique_keys)
    if not isinstance(manifest, dict) or set(manifest) != {"version", "images"} or manifest["version"] != tag:
        raise ValueError
    images = manifest["images"]
    if not isinstance(images, dict) or any(
            not isinstance(d, str) or not re.fullmatch(DIGEST, d) for d in images.values()):
        raise ValueError
    if images.keys() == IMAGES.keys() - {"unbound"}:
        # Older releases run a third-party resolver from the Compose file.
        raise ManualUpdate
    if images.keys() != IMAGES.keys() or len(set(images.values())) != len(images):
        raise ValueError
    return ({role: f"{repo}@{images[role]}" for role, repo in IMAGES.items()},
            fetch("raw.githubusercontent.com", base + "docker-compose.yaml"))


def comparable(raw):
    return [line.rstrip() for line in raw.splitlines() if line.strip()]


def installation_file(path=None):
    if path is None:
        path = os.environ.get("AWG_INSTALL_FILE", "")
    if not re.fullmatch(r"/(?:[A-Za-z0-9._ -]+/)+docker-compose\.yaml", path) or ".." in Path(path).parts:
        raise ManualUpdate
    return path


def snapshot():
    check_paths()
    source, env = COMPOSE.read_bytes(), ENV.read_bytes()
    if comparable(source) != comparable(TEMPLATE.read_bytes()):
        raise ManualUpdate
    for line in env.splitlines():
        if re.match(rb"\s*(?:export\s+)?(?:DOCKER_|COMPOSE_(?!PROJECT_NAME\s*=))", line):
            raise ManualUpdate
    # Use the same input for apply and rollback. Only the worker sees .env.
    atomic_write(SNAPSHOT, env, 0o600)
    return source, sha256(env).digest()


def container_ids():
    # Include stopped containers and services removed from the current template.
    # A worker has no Compose project label, so it is excluded during self-update.
    ids = docker("container", "ls", "--all", "--quiet", "--no-trunc", "--filter",
                 f"label=com.docker.compose.project={PROJECT}").splitlines()
    if len(ids) != len(SERVICES) or any(not re.fullmatch("[0-9a-f]{64}", i) for i in ids):
        raise ValueError
    return ids


def verify_volumes(container, expected):
    """Check each target against (Docker volume name, read-only flag, subpath)."""
    # Inspect reports effective access in Mounts, but the selected directory only
    # in HostConfig.Mounts. Compose can put whole-volume mounts in Binds instead.
    host = container["HostConfig"]
    actual = [m for m in container["Mounts"] if m["Type"] == "volume"]
    specs = [m for m in host.get("Mounts") or [] if m["Type"] == "volume"]
    by_target = {m["Target"]: m for m in specs}
    if (len(actual) != len(expected) or {m["Destination"] for m in actual} != expected.keys()
            or len(by_target) != len(specs) or not by_target.keys() <= expected.keys()):
        raise ManualUpdate
    for mount in actual:
        target = mount["Destination"]
        name, read_only, subpath = expected[target]
        if mount.get("Name") != name or mount.get("RW") is not (not read_only):
            raise ManualUpdate
        spec = by_target.get(target)
        if spec is None:
            short = f"{name}:{target}:{'ro' if read_only else 'rw'}"
            if subpath or short not in (host.get("Binds") or []):
                raise ManualUpdate
            continue
        options = spec.get("VolumeOptions") or {}
        if (spec.get("Source") != name or spec.get("ReadOnly", False) is not read_only
                or options.get("Subpath", "") != subpath
                or (subpath and options.get("NoCopy") is not True)):
            raise ManualUpdate


def verify_runtime():
    # Refuse to apply unapplied .env edits or an installation from another project.
    config = json.loads(compose("config", "--format", "json"))
    if config["name"] != PROJECT or set(config["services"]) != set(SERVICES):
        raise ManualUpdate
    try:
        ids = container_ids()
    except ValueError as error:
        raise ManualUpdate from error
    seen = set()
    for container in json.loads(docker("container", "inspect", *ids)):
        live = container["Config"]
        labels = live["Labels"]
        name = labels["com.docker.compose.service"]
        if labels["com.docker.compose.project"] != PROJECT or name not in SERVICES or name in seen:
            raise ManualUpdate
        seen.add(name)
        desired = config["services"][name]
        if desired.get("image") != IMAGES[ROLES[name]] + ":latest":
            raise ManualUpdate
        current = dict(item.split("=", 1) for item in live["Env"] if "=" in item)
        if any(current.get(k) != v for k, v in desired.get("environment", {}).items()):
            raise ManualUpdate
        if any(labels.get(k) != v for k, v in desired.get("labels", {}).items()):
            raise ManualUpdate
        mounts = {m["Destination"]: m for m in container["Mounts"]}
        volumes = {}
        for mount in desired.get("volumes", []):
            target = mount["target"]
            read_only = mount.get("read_only", False)
            if mount["type"] == "volume":
                volumes[target] = (config["volumes"][mount["source"]]["name"], read_only,
                                   (mount.get("volume") or {}).get("subpath", ""))
            elif mount["type"] == "bind":
                actual = mounts.get(target, {})
                expected = installation_file() if target == str(COMPOSE) else mount["source"]
                if (actual.get("Type") != "bind" or actual.get("Source") != expected
                        or actual.get("RW") is not (not read_only)):
                    raise ManualUpdate
        verify_volumes(container, volumes)
    if seen != set(SERVICES):
        raise ManualUpdate


def active():
    ids = container_ids()
    fields = ('{{index .Config.Labels "com.docker.compose.service"}} {{.Image}} '
              '{{.State.Status}} {{if .State.Health}}{{.State.Health.Status}}{{end}}')
    result = {}
    for row in docker("container", "inspect", "--format", fields, *ids).splitlines():
        service, image, state, health = row.split()
        if (state, health) != ("running", "healthy") or not re.fullmatch(DIGEST, image):
            raise ValueError
        result[service] = image
    if set(result) != set(SERVICES):
        raise ValueError
    return result


def installed():
    return compose("exec", "-T", "web", "cat", "/web/release-version")


def start(images):
    # Relative paths inside the worker are not paths on the Docker host.
    override = {"services": {name: {"image": images[name]} for name in ROLES}}
    override["services"]["updater"]["volumes"] = [
        {"type": "bind", "source": installation_file(), "target": str(COMPOSE), "read_only": True}
    ]
    compose("-f", "-", "up", "--wait", "--wait-timeout", "180", "--no-build",
            "--pull", "never", *SERVICES, data=json.dumps(override).encode(), timeout=240)


def verify(expected, tag):
    if active() != expected or installed() != tag:
        raise ValueError
    try:
        verify_runtime()
    except ManualUpdate as error:
        # Once containers were replaced, a mismatch means apply/rollback failed.
        raise ValueError from error


def tag_id(target):
    image = docker("image", "ls", "--no-trunc", "--quiet", target)
    if image and not re.fullmatch(DIGEST, image):
        raise ValueError
    return image or None


def restore_tags(changed):
    restored = True
    for target, (prior, applied) in changed.items():
        try:
            found = tag_id(target)
            if found == prior:
                continue
            if found != applied:
                raise TagConflict
            if prior is None:
                docker("image", "rm", "--no-prune", target)
            else:
                docker("image", "tag", prior, target)
            if tag_id(target) != prior:
                raise TagConflict
        except Exception as error:
            journal("rollback-tags", error)
            restored = False
    return restored


def update(job):
    deadline = time.monotonic() + 25 * 60
    status(job, "verify", 5)
    source, environment = snapshot()
    verify_runtime()
    current = installed()
    refs, remote = release(job["version"], current)
    if comparable(source) != comparable(remote):
        raise ManualUpdate
    old = active()
    # A prior manual pull can put :latest on a different image from the
    # running service. Snapshot every tag, including absent ones, up front.
    before = {repo + ":latest": tag_id(repo + ":latest") for repo in IMAGES.values()}
    ids = {}
    for step, (role, ref) in enumerate(refs.items()):
        status(job, "pull", 10 + step * 10)
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise TimeoutError
        docker("pull", ref, timeout=min(180, remaining))
        ids[role] = docker("image", "inspect", "--format", "{{.Id}}", ref)
        if not re.fullmatch(DIGEST, ids[role]):
            raise ValueError
    verify_runtime()
    if active() != old or any(tag_id(target) != prior for target, prior in before.items()):
        raise ManualUpdate

    # A local preview may use different web and events builds. Pin both
    # actual running images independently before replacing any container.
    previous = {name: f"{PROJECT}/rollback:{name}" for name in ROLES}
    for name in ROLES:
        docker("image", "tag", old[name], previous[name])
    expected = {name: ids[role] for name, role in ROLES.items()}
    targets = {repo + ":latest": ids[role] for role, repo in IMAGES.items()}
    changed = {}
    check_paths()
    if source != COMPOSE.read_bytes() or environment != sha256(ENV.read_bytes()).digest():
        raise ManualUpdate
    if time.monotonic() >= deadline:
        raise TimeoutError
    status(job, "apply", 65)
    stage = "apply"
    try:
        start({name: refs[role] for name, role in ROLES.items()})
        stage = "health"
        status(job, "health", 90)
        verify(expected, job["version"])
        stage = "retag"
        for target, image in targets.items():
            if tag_id(target) != before[target]:
                raise TagConflict
            if before[target] != image:
                # The daemon may have succeeded even if the CLI times out.
                changed[target] = (before[target], image)
                docker("image", "tag", image, target)
        if any(tag_id(target) != image for target, image in targets.items()):
            raise TagConflict
    except Exception as error:
        journal(stage, error)
        with suppress(OSError):
            status(job, "rollback", 95)
        try:
            start(previous)
            verify(old, current)
        finally:
            restored = restore_tags(changed)
        return "rolled_back" if restored else "failed"
    return "done"


def execute(job):
    """Run with the volume lock held, independent of the listener's lifetime."""
    try:
        result = update(job)
    except ManualUpdate:
        result = "manual"
    except Exception as error:
        journal(job["phase"], error)
        result = "failed"
    status(job, result)


def serve(connection):
    """Accept only after taking the lock that survives listener replacement."""
    try:
        job = request(connection)
        check_paths()
    except (OSError, ValueError, ManualUpdate):
        return reply(connection, b'{"accepted":false,"error":"invalid"}')
    try:
        with locks():
            status(job, "queued", 0)
            reply(connection, b'{"accepted":true}')
            connection.close()
            execute(job)
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        journal("status" if "phase" in job else "queued", error)
        if "phase" not in job:
            reply(connection, b'{"accepted":false,"error":"busy"}')
