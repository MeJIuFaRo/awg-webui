"""Manual Linux Docker test: python3 tests/updater_integration.py awg-webui/updater:local"""
import json
import os
from pathlib import Path
import re
import secrets
import signal
import subprocess
import sys
import tempfile
import time


PROJECT = "awgqa08" + secrets.token_hex(8)
OWNER = "org.awg-webui.qa"
LABEL = OWNER + "=" + PROJECT
ROLES = ("web", "awg", "warp", "updater", "unbound")
SERVICES = {*ROLES, "events"}
OLD, BAD, GOOD = "v0.8.0", "v0.8.1", "v0.8.2"
RUN = "/run/awg-webui-update"
DOCKER = ("docker", "--host", "unix:///var/run/docker.sock")


def docker(*args, cwd=None, timeout=60):
    env = {k: v for k, v in os.environ.items() if not k.startswith(("COMPOSE_", "DOCKER_"))}
    return subprocess.check_output((*DOCKER, *args), cwd=cwd, env=env, text=True, timeout=timeout).strip()


def tag(name, version="latest"):
    return f"{PROJECT}/{name}:{version}"


def require(condition, reason):
    if not condition:
        raise RuntimeError(reason)


# The worker still runs the real Docker CLI, real validation, start and rollback.
# The QA image has no production registry references in its release lookup.
WRAPPER = """
import json
import os
from pathlib import Path
import socket
import sys
import time
sys.path.insert(0, "/app")
import updater_service as service
e = service.engine
assert e.PROJECT == PROJECT
e.IMAGES = {role: PROJECT + "/" + role for role in e.IMAGES}
def release(tag, current):
    assert tag in ("v0.8.1", "v0.8.2") and e.version(tag) > e.version(current)
    # Test the ephemeral worker itself, after the listener handed off a real job.
    # The probes were created by events in its mounted volume, never in the image.
    me, = json.loads(e.docker("container", "inspect", socket.gethostname()))
    mounts = [m for m in me["Mounts"] if m["Type"] == "volume"]
    assert len(mounts) == 2
    log, = [m for m in mounts if m["Name"] == PROJECT + "_events_data"]
    assert log["Destination"] == "/run/awg-logging" and not log["RW"]
    directory = Path(log["Destination"])
    assert os.statvfs(directory).f_flag & os.ST_RDONLY
    assert (directory / "public").read_text() == PROJECT
    assert {p.name for p in directory.iterdir()} == {"public"}
    assert not (directory.parent / "events/private").exists()
    assert not Path("/qa-events/events/private").exists()
    (e.RUN / ("logging-isolated-" + tag)).touch()
    return {role: repo + ":" + tag for role, repo in e.IMAGES.items()}, e.TEMPLATE.read_bytes()
real = e.docker
def local(*args, **kwargs):
    if args[0] == "pull":
        assert args[1] in {repo + ":" + tag for repo in e.IMAGES.values() for tag in ("v0.8.1", "v0.8.2")}
        return ""
    return real(*args, **kwargs)
e.release, e.docker = release, local
if sys.argv[1] == "listen" and VERSION == "v0.8.1":
    # Fail the replacement listener only after the new resolver is running.
    # The final state alone cannot distinguish rollback from a skipped service.
    deadline = time.monotonic() + 10
    while time.monotonic() < deadline:
        if e.docker("ps", "--quiet", "--filter", "label=com.docker.compose.project=" + PROJECT,
                    "--filter", "label=com.docker.compose.service=unbound",
                    "--filter", "ancestor=" + e.IMAGES["unbound"] + ":" + VERSION,
                    "--filter", "health=healthy"):
            (e.RUN / "bad-started").touch()
            break
        time.sleep(0.25)
    sys.exit(1)
service.main(sys.argv[1])
"""

CLIENT = """
import json, socket, sys
with socket.socket(socket.AF_UNIX) as conn:
    conn.settimeout(10)
    conn.connect('/run/awg-webui-update/control.sock')
    conn.sendall(sys.argv[1].encode() + b'\\n')
    print(conn.makefile().readline())
"""


def template():
    raw = Path(__file__).resolve().parents[1].joinpath("docker-compose.yaml").read_text()
    header = raw[raw.index("x-runtime:"):raw.index("\nservices:\n") + 1]
    updater = raw[raw.index("  updater:\n"):raw.index("  web:\n", raw.index("  updater:\n"))]
    updater = updater.replace("mejiufaro/awg-webui-updater:latest", tag("updater"))
    require("image: " + tag("updater") in updater and "network_mode: none" in updater, "unexpected updater")
    result = header + "services:\n" + updater
    for service in sorted(SERVICES - {"updater"}):
        image = tag("web" if service == "events" else service)
        result += f"""  {service}:
    image: {image}
    network_mode: none
    user: "10001:10001"
    read_only: true
    cap_drop: [ALL]
    entrypoint: ["sleep", "86400"]
    healthcheck:
      test: ["CMD", "true"]
      interval: 1s
"""
        if service == "web":
            result += f"    volumes: [updater_data:{RUN}:ro]\n"
        elif service == "events":
            result += "    volumes: [events_data:/qa-events]\n"
        elif service == "unbound":
            result += "    volumes: [*log-mount]\n"
    return result + "volumes:\n" + "".join(
        f"  {v}:\n    labels: [{LABEL}]\n" for v in ("updater_data", "events_data"))


def build(base, context, yaml):
    (context / "docker-compose.yaml").write_text(yaml)
    (context / "Dockerfile").write_text(f"""FROM {base}
LABEL {LABEL}
RUN mkdir -p /qa-events/logging /qa-events/events && chown 10001:10001 /qa-events/logging /qa-events/events
COPY docker-compose.yaml qa.py /app/
COPY release-version /web/release-version
ENTRYPOINT ["python3", "-I", "-B", "/app/qa.py"]
CMD ["listen"]
""")
    ids = {}
    for version in (OLD, BAD, GOOD):
        (context / "qa.py").write_text(f"PROJECT={PROJECT!r}\nVERSION={version!r}\n" + WRAPPER)
        (context / "release-version").write_text(version + "\n")
        for role in ROLES:
            ref = tag(role, version)
            docker("build", "--quiet", "--network=none", "--pull=false", "--label", OWNER + ".role=" + role,
                   "--tag", ref, ".", cwd=context, timeout=120)
            image = docker("image", "inspect", "--format", "{{.Id}}", ref)
            require(re.fullmatch("sha256:[0-9a-f]{64}", image) and image not in ids.values(), "invalid build ID")
            ids[version, role] = image
    for role in ROLES:
        docker("image", "tag", ids[OLD, role], tag(role))
    return ids


def owned_containers():
    ids = docker("ps", "-aq", "--no-trunc", "--filter", "label=" + LABEL).splitlines()
    return json.loads(docker("container", "inspect", *ids)) if ids else []


def worker_running():
    return bool(docker("ps", "-aq", "--filter", "label=" + LABEL,
                       "--filter", f"name=^/{PROJECT}-updater-job$"))


def test_stack(directory, ids):
    def compose(*args):
        return docker("compose", "-p", PROJECT, "--env-file", ".env",
                      "-f", "docker-compose.yaml", *args, cwd=directory)

    def web(*args):
        return compose("exec", "-T", "web", *args)

    def request(payload):
        return json.loads(web("python3", "-c", CLIENT, json.dumps(payload)))

    def verify(version):
        containers = owned_containers()
        require(len(containers) == len(SERVICES), "unexpected container count")
        services = {}
        for item in containers:
            labels = item["Config"]["Labels"]
            service = labels["com.docker.compose.service"]
            role = "web" if service == "events" else service
            require(labels["com.docker.compose.project"] == PROJECT and
                    item["State"]["Health"]["Status"] == "healthy" and
                    item["Image"] == ids[version, role], service)
            services[service] = item["Id"]
        require(set(services) == SERVICES and web("cat", "/web/release-version") == version, "version")
        require(compose("exec", "-T", "updater", "cat", "/run/awg-logging/public") == PROJECT,
                "updater cannot read the logging subpath")
        compose("exec", "-T", "updater", "test", "!", "-e", "/run/awg-logging/events/private")
        require(request({}) == {"accepted": False, "error": "invalid"}, "listener unavailable")
        for role in ROLES:
            require(docker("image", "inspect", "--format", "{{.Id}}", tag(role)) == ids[version, role], role)
        return services

    compose("up", "--pull", "never", "--no-build", "--wait", "--wait-timeout", "40")
    compose("exec", "-T", "events", "sh", "-ec",
            'printf %s "$1" > /qa-events/logging/public && printf private > /qa-events/events/private',
            "sh", PROJECT)
    previous = verify(OLD)
    for version, phase in [(BAD, "rolled_back"), (GOOD, "done")]:
        job = {"version": version, "id": secrets.token_hex(16)}
        require(request(job) == {"accepted": True}, "job rejected")
        deadline = time.monotonic() + 520
        while worker_running() and time.monotonic() < deadline:
            time.sleep(1)
        require(not worker_running(), "worker timed out")
        state = json.loads(web("cat", RUN + "/status.json"))
        require(state == dict(job, phase=phase, percent=100), state)
        web("test", "-f", RUN + "/logging-isolated-" + version)
        require(compose("exec", "-T", "events", "cat", "/qa-events/events/private") == "private",
                "missing private events probe")
        if version == BAD:
            web("test", "-f", RUN + "/bad-started")
        current = verify(OLD if version == BAD else GOOD)
        for name in ("updater", "unbound"):
            require(current[name] != previous[name], name + " was not recreated")
            print(PROJECT, phase, name, previous[name][:12], "->", current[name][:12], flush=True)
        print(PROJECT, "worker logging isolation verified", flush=True)
        previous = current


def cleanup():
    # Stop an interrupted worker before inspecting the final service set.
    for worker in (True, False):
        for item in owned_containers():
            labels = item["Config"]["Labels"]
            if labels.get(OWNER) != PROJECT:
                continue
            if worker and item["Name"] == "/" + PROJECT + "-updater-job":
                docker("container", "rm", "-f", item["Id"])
            elif not worker and labels.get("com.docker.compose.project") == PROJECT:
                docker("container", "rm", "-f", item["Id"])
    for volume in docker("volume", "ls", "-q", "--filter", "label=" + LABEL).splitlines():
        if volume in (PROJECT + "_updater_data", PROJECT + "_events_data"):
            docker("volume", "rm", volume)
    allowed = {tag(role, version) for role in ROLES for version in ("latest", OLD, BAD, GOOD)}
    for service in SERVICES:
        allowed.update((f"{PROJECT}/rollback:{service}", f"awg-webui/rollback:{PROJECT}-{service}"))
    images = docker("image", "ls", "--filter", "label=" + LABEL, "--format", "{{.Repository}}:{{.Tag}}")
    for name in allowed.intersection(images.splitlines()):
        docker("image", "rm", "--no-prune", name)
    require(not owned_containers() and not docker("volume", "ls", "-q", "--filter", "label=" + LABEL)
            and not docker("image", "ls", "-q", "--filter", "label=" + LABEL), "QA resources remain")


def main(base):
    require(re.fullmatch(r"awg-webui/updater:[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}", base), "expected local updater image")
    docker("image", "inspect", "--format", "{{.Id}}", base)
    require(PROJECT not in docker("ps", "-a", "--format", "{{.Names}} {{.Labels}}")
            and PROJECT not in docker("volume", "ls", "-q")
            and PROJECT not in docker("image", "ls", "--format", "{{.Repository}}:{{.Tag}}"), "collision")
    print("Isolated project", PROJECT, flush=True)
    signal.signal(signal.SIGTERM, signal.default_int_handler)
    with tempfile.TemporaryDirectory(prefix=PROJECT, dir="/tmp") as work:
        context, directory = Path(work) / "build", Path(work) / "install"
        context.mkdir()
        directory.mkdir()
        yaml = template()
        (directory / "docker-compose.yaml").write_text(yaml)
        (directory / ".env").write_text(f"COMPOSE_PROJECT_NAME={PROJECT}\nEVENTS_PORT=65534\n")
        try:
            test_stack(directory, build(base, context, yaml))
        finally:
            cleanup()
    print("QA cleanup verified", flush=True)


if __name__ == "__main__":
    main(sys.argv[1])
