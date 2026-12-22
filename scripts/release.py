"""Prepare GitHub Release files from a checked-out AWG WebUI revision."""
import argparse
from collections import Counter
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile

MANIFEST = "deploy/release.json"
IMAGE = "mejiufaro/awg-webui"
SERVICES = {
    "web": "web", "events": "web", "awg": "awg", "warp": "warp",
    "updater": "updater", "unbound": "unbound",
}
IMAGE_COUNTS = Counter(SERVICES.values())
LAST_FOUR_IMAGE_RELEASE = "v0.9.2"
NUMBER = r"(?:0|[1-9][0-9]*)"
TAG = rf"v{NUMBER}\.{NUMBER}\.{NUMBER}"
DIGEST = r"sha256:[0-9a-f]{64}"
UPSTREAM = {
    "amneziawg-go": ("3.1.20261116", "5390f79949b9972669d006de95778ea9883fc16f7712a8b9ebfe63f96b52cf57"),
    "amneziawg-tools": ("3.1.20260812", "dbd8ce0748d835d18f30bb76720246b7bfc80bd09cd17c379b1c59f683a18493"),
}


def version(tag):
    if not isinstance(tag, str) or not re.fullmatch(TAG, tag):
        raise ValueError(f"Expected a stable vX.Y.Z tag, got {tag!r}")
    return tuple(map(int, tag[1:].split(".")))


def unique_keys(pairs):
    result = dict(pairs)
    if len(result) != len(pairs):
        raise ValueError(f"Duplicate key in {MANIFEST}")
    return result


def manifest(raw, *, allow_previous=False):
    data = json.loads(raw, object_pairs_hook=unique_keys)
    if not isinstance(data, dict) or set(data) != {"version", "images"}:
        raise ValueError(f"Expected version and images in {MANIFEST}")
    version(data["version"])
    images = data["images"]
    expected = set(IMAGE_COUNTS)
    if (allow_previous and data["version"] == LAST_FOUR_IMAGE_RELEASE
            and isinstance(images, dict) and "unbound" not in images):
        expected.remove("unbound")
    if not isinstance(images, dict) or images.keys() != expected:
        raise ValueError(f"Expected images {', '.join(sorted(expected))} in {MANIFEST}")
    for role, digest in images.items():
        if not isinstance(digest, str) or not re.fullmatch(DIGEST, digest):
            raise ValueError(f"Invalid digest for {role} in {MANIFEST}")
    if len(set(images.values())) != len(images):
        raise ValueError(f"Expected a distinct digest for each image in {MANIFEST}")
    return data["version"], images


def read_services(compose):
    raw = subprocess.check_output(
        ["docker", "compose", "--env-file", "config/.env.example",
         "-f", "-", "config", "--format", "json"], input=compose,
    )
    return json.loads(raw)["services"]


def release_compose(compose):
    """Validate image references without rewriting the installation template."""
    text = compose.decode("utf-8")
    images = {}
    for role, expected in IMAGE_COUNTS.items():
        repo = IMAGE if role == "web" else f"{IMAGE}-{role}"
        images[role] = f"{repo}:latest"
        # A variable defaulting to latest could resolve differently on another host.
        pattern = rf"(?m)^    image: +{re.escape(images[role])}[ \t]*(?:#.*)?\r?$"
        if len(re.findall(pattern, text)) != expected:
            raise ValueError(f"Unexpected number of {repo}:latest image lines")

    services = read_services(compose)
    if set(services) != set(SERVICES):
        raise ValueError("Unexpected service set in Compose")
    for service, role in SERVICES.items():
        if services[service].get("image") != images[role]:
            raise ValueError(f"Unexpected image for {service}")
    return compose


def candidate(before, current):
    if not re.fullmatch(r"[a-f0-9]{40}", before) or before == "0" * 40:
        raise ValueError("Missing previous main commit")
    if subprocess.check_output(["git", "ls-tree", "--name-only", before, "--", MANIFEST]):
        previous = subprocess.check_output(["git", "show", f"{before}:{MANIFEST}"])
        old = json.loads(previous, object_pairs_hook=unique_keys)["version"]
    else:
        # Only the migration from the old, versioned Compose layout needs this.
        previous = subprocess.check_output(["git", "show", f"{before}:docker-compose.yaml"])
        old = read_services(previous)["web"]["image"].split("@")[0].removeprefix(IMAGE + ":")
    return current if version(current) > version(old) else ""


def checksum(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def sources(dest):
    """Build fresh vendor trees. Upstream archives are data, never executed."""
    dockerfile = Path("deploy/Dockerfile").read_text()
    if f"FROM amneziavpn/amneziawg-go:{UPSTREAM['amneziawg-go'][0]}@" not in dockerfile:
        raise ValueError("Update the AmneziaWG source versions and checksums")
    with tempfile.TemporaryDirectory() as work:
        root = Path(work)
        for module, folder in (("app", "vendor"), ("dns", "dns/vendor")):
            subprocess.run(["go", "mod", "vendor", "-o", str(root / folder)], cwd=module, check=True)
            subprocess.run(["go", "mod", "verify"], cwd=module, check=True)
        for name, (release, sha) in UPSTREAM.items():
            path = root / f"{name}-{release}.tar.gz"
            url = f"https://codeload.github.com/amnezia-vpn/{name}/tar.gz/refs/tags/v{release}"
            subprocess.run(["curl", "-fsSL", "--retry", "3", "--max-time", "90",
                            "--proto", "=https", "-o", str(path), url], check=True)
            if checksum(path) != sha:
                raise ValueError(f"Source checksum mismatch for {name}")
        subprocess.run(["tar", "--sort=name", "--mtime=@0", "--owner=0", "--group=0",
                        "--numeric-owner", "-czf", str(dest.resolve()), "-C", work,
                        *sorted(p.name for p in root.iterdir())], check=True)


def package(out, tag, compose_yaml):
    out.mkdir()
    template = Path("config/.env.example")
    password_lines = [line for line in template.read_bytes().splitlines()
                      if re.match(rb"\s*(?:export\s+)?WEB_PASSWORD\b", line)]
    if password_lines != [b"WEB_PASSWORD="]:
        raise ValueError("The password in the release template must be empty")
    compose, env = out / "docker-compose.yaml", out / "env.example"
    archive = out / f"sources-{tag}.tar.gz"
    compose.write_bytes(compose_yaml)
    shutil.copyfile(template, env)
    sources(archive)
    sums = "".join(f"{checksum(path)}  {path.name}\n" for path in (compose, env, archive))
    (out / "SHA256SUMS").write_text(sums, encoding="utf-8")


def notes(tag, repo):
    base = f"https://github.com/{repo}/blob/{tag}"
    install = ("Для v0.6.0 нужна чистая установка. Не выполняйте обновление поверх v0.5.2. "
               if tag == "v0.6.0" else "Перед обновлением сверьтесь с инструкцией для своей версии. ")
    text = Path("docs/changelog.md").read_text(encoding="utf-8")
    heading = re.search(rf"(?m)^## {re.escape(tag)}[ \t]*$", text)
    changes = ""
    if heading:
        changes = re.split(r"(?m)^## ", text[heading.end():], maxsplit=1)[0].strip()
        changes = re.sub(r"\]\((?![a-z]+:|#|/)", f"]({base}/docs/", changes)
    return (changes + "\n\n" if changes else "") + (
        f"[Установка]({base}/README.md#установка) · [Обновление]({base}/README.md#обновление) · "
        "[Docker Hub](https://hub.docker.com/r/mejiufaro/awg-webui/tags)\n\n"
        "Для новой установки сохраните docker-compose.yaml и переименуйте env.example в .env. "
        "Образы `mejiufaro` используют `:latest`. "
        f"{install}"
        "Контрольные суммы файлов приведены в SHA256SUMS.\n"
    )


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--before", help="Compare against the previous main SHA")
    output = parser.add_mutually_exclusive_group()
    output.add_argument("--output", type=Path, help="Build release files in a new directory")
    output.add_argument("--preview", type=Path, help="Build preview files in a new directory")
    output.add_argument("--compose", action="store_true", help="Print the validated Compose template")
    output.add_argument("--validate-release", action="store_true", help="Require a complete release manifest")
    args = parser.parse_args(argv)
    raw = Path(MANIFEST).read_bytes()
    tag, _ = manifest(raw, allow_previous=not (args.output or args.validate_release))
    if args.before is not None:
        tag = candidate(args.before, tag)
        if tag:
            manifest(raw)
    destination = args.output or args.preview
    if (destination or args.compose) and tag:
        compose_yaml = release_compose(Path("docker-compose.yaml").read_bytes())
        if args.compose:
            sys.stdout.buffer.write(compose_yaml)
        else:
            package(destination, tag, compose_yaml)
            (destination / "NOTES.md").write_text(notes(tag, os.environ["GITHUB_REPOSITORY"]), encoding="utf-8")
    if not args.compose:
        print(f"tag={tag}")


if __name__ == "__main__":
    main()
