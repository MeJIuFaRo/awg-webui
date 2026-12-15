"""Prepare GitHub Release files from a checked-out AWG WebUI revision."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile

IMAGE = "mejiufaro/awg-webui:"
SERVICES = {
    "web": "", "init": "", "awg": "awg-", "dns": "dns-",
    "wgcf": "warp-", "masque": "warp-", "edge": "edge-", "panel-addresses": "edge-",
}
NUMBER = r"(?:0|[1-9][0-9]*)"
TAG = rf"v{NUMBER}\.{NUMBER}\.{NUMBER}"
UPSTREAM = {
    "amneziawg-go": ("3.1.20261116", "5390f79949b9972669d006de95778ea9883fc16f7712a8b9ebfe63f96b52cf57"),
    "amneziawg-tools": ("3.1.20260812", "dbd8ce0748d835d18f30bb76720246b7bfc80bd09cd17c379b1c59f683a18493"),
}


def version(tag):
    if not re.fullmatch(TAG, tag):
        raise ValueError(f"Expected a stable vX.Y.Z tag, got {tag!r}")
    return tuple(map(int, tag[1:].split(".")))


def compose_tag(services):
    """Require one coherent, digest-pinned set, including shared images."""
    images = {}
    for service, prefix in SERVICES.items():
        image = services[service]["image"]
        match = re.fullmatch(re.escape(IMAGE + prefix) + rf"({TAG})@sha256:[0-9a-f]{{64}}", image)
        if not match:
            raise ValueError(f"Unexpected image for {service}")
        if images.setdefault(prefix, image) != image:
            raise ValueError(f"Inconsistent image for {service}")
    tags = {image.split("@")[0].removeprefix(IMAGE + prefix) for prefix, image in images.items()}
    if len(tags) != 1:
        raise ValueError("Mixed AWG WebUI versions in Compose")
    return tags.pop()


def read_services(compose):
    raw = subprocess.check_output(
        ["docker", "compose", "--env-file", "config/.env.example",
         "-f", "-", "config", "--format", "json"], input=compose,
    )
    return json.loads(raw)["services"]


def candidate(before, current):
    if not re.fullmatch(r"[a-f0-9]{40}", before) or before == "0" * 40:
        raise ValueError("Missing previous main commit")
    # Older layouts can lack services that are mandatory for the new version.
    previous = subprocess.check_output(["git", "show", f"{before}:docker-compose.yaml"])
    old = read_services(previous)["web"]["image"].split("@")[0].removeprefix(IMAGE)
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


def package(out, tag):
    out.mkdir()
    template = Path("config/.env.example")
    password_lines = [line for line in template.read_bytes().splitlines()
                      if re.match(rb"\s*(?:export\s+)?WEB_PASSWORD\b", line)]
    if password_lines != [b"WEB_PASSWORD="]:
        raise ValueError("The password in the release template must be empty")
    compose, env = out / "docker-compose.yaml", out / "env.example"
    archive = out / f"sources-{tag}.tar.gz"
    shutil.copyfile("docker-compose.yaml", compose)
    shutil.copyfile(template, env)
    sources(archive)
    sums = "".join(f"{checksum(path)}  {path.name}\n" for path in (compose, env, archive))
    (out / "SHA256SUMS").write_text(sums, encoding="utf-8")


def notes(tag, repo):
    base = f"https://github.com/{repo}/blob/{tag}"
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
        "При обновлении сохраните существующий .env и именованные тома. "
        "Контрольные суммы файлов приведены в SHA256SUMS.\n"
    )


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--before", help="Compare against the previous main SHA")
    parser.add_argument("--output", type=Path, help="Build files in a new directory")
    args = parser.parse_args()
    tag = compose_tag(read_services(Path("docker-compose.yaml").read_bytes()))
    if args.before is not None:
        tag = candidate(args.before, tag)
    if args.output and tag:
        package(args.output, tag)
        (args.output / "NOTES.md").write_text(notes(tag, os.environ["GITHUB_REPOSITORY"]), encoding="utf-8")
    print(f"tag={tag}")


if __name__ == "__main__":
    main()
