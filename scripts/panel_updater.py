"""Handle one systemd-accepted update request on the local Docker host."""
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
COMPOSE = Path("docker-compose.yaml")
ENV = Path(".env")
REPO = "MeJIuFaRo/awg-webui"
ROLES = {"web": "web", "events": "web", "awg": "awg", "warp": "warp", "edge": "edge"}
SERVICES = (*ROLES, "unbound")
IMAGES = {role: "mejiufaro/awg-webui" + ("" if role == "web" else "-" + role)
          for role in dict.fromkeys(ROLES.values())}
DIGEST = r"sha256:[0-9a-f]{64}"
TAG = r"[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}"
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


def journal(stage, error):
    # Never include exception messages, command arguments, output or job data.
    with suppress(OSError):
        print(f"stage={stage} error={type(error).__name__}", file=sys.stderr, flush=True)


def docker(*args, data=b"", timeout=20):
    command = ["/usr/bin/docker", "--host", "unix:///var/run/docker.sock", *args]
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
    return docker("compose", "--env-file", str(ENV), "-f", str(COMPOSE), *args, **kwargs)


def check_paths():
    for path in (Path("."), RUN, COMPOSE, ENV):
        info = path.lstat()
        expected = stat.S_ISREG if path in (COMPOSE, ENV) else stat.S_ISDIR
        if info.st_uid != 0 or info.st_mode & 0o022 or not expected(info.st_mode):
            raise ValueError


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
    # The panel takes a shared lock on RUN for writes. The cold backup and
    # restore scripts use the local Docker volumes directory as their mutex.
    with locked_directory(RUN):
        root = Path(docker("info", "--format", "{{.DockerRootDir}}", timeout=4))
        if not root.is_absolute():
            raise ValueError
        with locked_directory(root.resolve(strict=True) / "volumes"):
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
    if not isinstance(images, dict) or images.keys() != IMAGES.keys():
        raise ValueError
    if any(not isinstance(d, str) or not re.fullmatch(DIGEST, d) for d in images.values()):
        raise ValueError
    return ({role: f"{repo}@{images[role]}" for role, repo in IMAGES.items()},
            fetch("raw.githubusercontent.com", base + "docker-compose.yaml"))


def template(raw):
    """Recognize the installation template, never evaluate downloaded YAML."""
    output = []
    seen, images, policies = set(), {}, set()
    services = False
    name = None
    for line in raw.decode("utf-8").splitlines(keepends=True):
        text = line.rstrip()
        if text and not text.lstrip().startswith("#"):
            if not text.startswith(" "):
                services, name = text == "services:", None
            elif services and not text.startswith("    "):
                match = re.fullmatch(r"  ([a-z]+):", text)
                if not match or match[1] not in SERVICES or match[1] in seen:
                    raise ManualUpdate
                name = match[1]
                seen.add(name)
            elif services and text.startswith("    pull_policy:"):
                if name not in ROLES or name in policies or not re.fullmatch(r"    pull_policy: +never", text):
                    raise ManualUpdate
                policies.add(name)
                continue
            elif services and text.startswith("    image:"):
                match = re.fullmatch(r"    image: +(\S+)", text)
                if not match or name is None or name in images:
                    raise ManualUpdate
                images[name] = image = match[1]
                if name == "unbound":
                    if not re.fullmatch(rf"mvance/unbound:{TAG}@{DIGEST}", image):
                        raise ManualUpdate
                else:
                    role = ROLES[name]
                    repo = IMAGES[role]
                    if not re.fullmatch(rf"(?:{repo}|awg-webui/{role}):{TAG}", image):
                        raise ManualUpdate
                    line = f"    image: {repo}:latest" + line[len(text):]
        output.append(line)
    if set(images) != set(SERVICES):
        raise ManualUpdate
    return "".join(output).encode(), images


def comparable(raw):
    return [line.rstrip() for line in raw.splitlines() if line.strip()]


def active():
    ids = compose("ps", "--quiet", *SERVICES).splitlines()
    if len(ids) != len(SERVICES) or any(not re.fullmatch("[0-9a-f]{64}", i) for i in ids):
        raise ValueError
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
    # Only the local, trusted project and a generated image map go to Compose.
    override = {"services": {name: {"image": images[name]} for name in ROLES}}
    compose("-f", "-", "up", "--wait", "--wait-timeout", "180", "--no-build",
            "--pull", "never", *SERVICES, data=json.dumps(override).encode(), timeout=240)


def verify(expected, tag):
    if active() != expected or installed() != tag:
        raise ValueError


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
    deadline = time.monotonic() + 25 * 60  # Reserve the rest of RuntimeMaxSec for apply/rollback.
    status(job, "verify", 5)
    source = COMPOSE.read_bytes()
    environment = sha256(ENV.read_bytes()).digest()
    current = installed()
    refs, remote = release(job["version"], current)
    clean, original = template(source)
    if comparable(clean) != comparable(template(remote)[0]):
        raise ManualUpdate
    old = active()
    if docker("image", "inspect", "--format", "{{.Id}}", original["unbound"]) != old["unbound"]:
        raise ManualUpdate
    # A prior manual pull can put :latest on a different image from the
    # running service. Snapshot every tag, including absent ones, up front.
    before = {repo + ":latest": tag_id(repo + ":latest") for repo in IMAGES.values()}
    ids = {}
    for step, (role, ref) in enumerate(refs.items()):
        status(job, "pull", 10 + step * 13)
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise TimeoutError
        docker("pull", ref, timeout=min(180, remaining))
        ids[role] = docker("image", "inspect", "--format", "{{.Id}}", ref)
        if not re.fullmatch(DIGEST, ids[role]):
            raise ValueError
    if active() != old or any(tag_id(target) != prior for target, prior in before.items()):
        raise ManualUpdate

    # A local preview may use different web and events builds. Pin both
    # actual running images independently before replacing any container.
    previous = {name: f"awg-webui/rollback:{name}" for name in ROLES}
    for name in ROLES:
        docker("image", "tag", old[name], previous[name])
    expected = {name: ids[role] for name, role in ROLES.items()}
    expected["unbound"] = old["unbound"]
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
        stage = "compose"
        if source != clean:
            if COMPOSE.read_bytes() != source:
                raise ValueError
            atomic_write(COMPOSE, clean, stat.S_IMODE(COMPOSE.stat().st_mode))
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


def serve(connection):
    try:
        job = request(connection)
        check_paths()
    except (OSError, ValueError):
        return reply(connection, b'{"accepted":false,"error":"invalid"}')

    accepted = False
    try:
        with locks():
            status(job, "queued", 0)
            accepted = True
            reply(connection, b'{"accepted":true}')
            try:
                result = update(job)
            except ManualUpdate:
                result = "manual"
            except Exception as error:
                journal(job["phase"], error)
                result = "failed"
            status(job, result)
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        journal("status" if accepted else "queued", error)
        if not accepted:
            reply(connection, b'{"accepted":false,"error":"busy"}')


if __name__ == "__main__":
    with socket.socket(fileno=0) as connection:
        serve(connection)
