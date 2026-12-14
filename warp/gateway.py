"""Private WARP gateway controller. Importing the module has no side effects."""
import base64
import contextlib
import hashlib
import ipaddress
import json
import os
import re
import signal
import socketserver
import subprocess
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler
from pathlib import Path


DATA = Path("/var/lib/awg-warp")
CLOUDFLARE = Path("/var/lib/cloudflare-warp")
SOCKET = Path("/run/gateway/control.sock")
NETWORK = ipaddress.IPv4Network("172.29.172.0/24")
TUNNELS = {"wgcf": "wgcf0", "masque": "CloudflareWARP"}
TABLE = "51907"


class Failure(Exception):
    """Only fixed messages, never command output or user-supplied values."""


class Cancelled(Exception):
    pass


def pause(cancel, seconds=0):
    if cancel.wait(seconds):
        raise Cancelled


def run(*args, data="", timeout=6, cwd=None, cancel=None, error="Не удалось настроить сеть шлюза"):
    options = dict(cwd=cwd, text=True, stdout=subprocess.PIPE,
                   stderr=subprocess.DEVNULL, errors="replace")
    try:
        if cancel is None:
            return subprocess.run(args, timeout=timeout, check=True, input=data, **options).stdout
        # Commands that may contact the outside world have no stdin. Reap
        # them promptly on disconnect, including an in-flight connection test.
        pause(cancel)
        deadline = time.monotonic() + timeout
        with subprocess.Popen(args, stdin=subprocess.DEVNULL, **options) as process:
            try:
                while True:
                    pause(cancel)
                    try:
                        output, _ = process.communicate(timeout=0.25)
                    except subprocess.TimeoutExpired:
                        if time.monotonic() >= deadline:
                            raise
                        continue
                    if process.returncode:
                        raise Failure(error)
                    return output
            finally:
                if process.poll() is None:
                    process.kill()
    except (OSError, subprocess.SubprocessError):
        raise Failure(error) from None


def address(value):
    if not isinstance(value, str):
        raise ValueError
    ip = ipaddress.IPv4Address(value)
    if ip not in NETWORK or ip in (NETWORK[0], NETWORK[1], NETWORK[-1]):
        raise ValueError
    return str(ip)


def own_ip():
    rows = json.loads(run("ip", "-j", "-4", "address", "show", "dev", "eth0"))
    ip, = [a["local"] for row in rows for a in row["addr_info"]
           if a["scope"] == "global" and a["prefixlen"] == NETWORK.prefixlen]
    return address(ip)


def probe(tunnel, cancel=None):
    result = run("curl", "--disable", "--noproxy", "*", "--proto", "=https", "-4fsS",
                 "--interface", "if!" + tunnel, "--connect-timeout", "3", "--max-time", "7",
                 "--max-filesize", "16384", "https://1.1.1.1/cdn-cgi/trace", timeout=9,
                 cancel=cancel, error="Нет ответа Cloudflare через туннель")
    if not {"warp=on", "warp=plus"}.intersection(result.splitlines()):
        raise Failure("Cloudflare не подтвердил выход через WARP")


def profile(path):
    """Extract only the safe subset needed by wg setconf. No hooks or DNS edits."""
    sections = {}
    current = None
    try:
        for raw in path.read_text(encoding="utf-8-sig").splitlines():
            line = raw.partition("#")[0].strip()
            if not line:
                continue
            if line in ("[Interface]", "[Peer]") and line not in sections:
                current = sections[line] = {}
                continue
            key, sep, value = line.partition("=")
            if current is None or not sep:
                raise ValueError
            current.setdefault(key.strip(), []).append(value.strip())
        iface, peer = sections["[Interface]"], sections["[Peer]"]
        private, = iface["PrivateKey"]
        public, = peer["PublicKey"]
        for key in (private, public):
            decoded = base64.b64decode(key, validate=True)
            if len(decoded) != 32 or not any(decoded):
                raise ValueError
        ips = [ipaddress.ip_interface(item.strip()) for row in iface["Address"] for item in row.split(",")]
        ipv4, = [ip for ip in ips if ip.version == 4]
        if ipv4.network.prefixlen != 32 or ipv4.ip in NETWORK or ipv4.ip.is_loopback:
            raise ValueError
        endpoint, = peer["Endpoint"]
        host, port = endpoint.rsplit(":", 1)
        if not re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9.-]{0,252}", host) or not 1 <= int(port) <= 65535:
            raise ValueError
        return private, public, str(ipv4), host, int(port)
    except (OSError, ValueError, KeyError):
        raise Failure("Профиль wgcf отсутствует или повреждён") from None


def endpoint_ip(host, attempt, cancel):
    try:
        candidates = [ipaddress.IPv4Address(host)]
    except ValueError:
        rows = run("getent", "ahostsv4", host, cancel=cancel, error="Нет IPv4 для узла wgcf")
        candidates = sorted({ipaddress.IPv4Address(row.split()[0]) for row in rows.splitlines() if row})
    candidates = [ip for ip in candidates if ip.is_global and not ip.is_multicast]
    if not candidates:
        raise Failure("Нет публичного IPv4 для узла wgcf")
    return str(candidates[attempt % len(candidates)])


# Pin the package from Cloudflare's signed Ubuntu noble amd64 index. Download
# only after consent. The release image contains neither the package nor its
# binaries. Keep the optional package cache separate from account backups.
WARP_PACKAGE = "cloudflare-warp_2026.9.3927.0_amd64.deb"
WARP_SHA256 = "1bd1dbd30b5b59ba17dd512340ee4a249d4ea370491efb1b225dab43b130ff63"
WARP_URL = "https://pkg.cloudflareclient.com/pool/noble/main/c/cloudflare-warp/" + WARP_PACKAGE


def prepare_masque(cancel, cache=Path("/var/cache/awg-warp"), bindir=Path("/usr/bin")):
    pause(cancel)
    commands = ("warp-cli", "warp-svc")
    if all((bindir / name).is_file() for name in commands):
        return
    cache.mkdir(mode=0o700, parents=True, exist_ok=True)
    package = cache / WARP_PACKAGE

    def verified(path):
        if not path.is_file():
            return False
        with path.open("rb") as f:
            return hashlib.file_digest(f, "sha256").hexdigest() == WARP_SHA256

    if not verified(package):
        with tempfile.TemporaryDirectory(dir=cache) as work:
            part = Path(work) / "download.deb"
            run("curl", "--proto", "=https", "--proto-redir", "=https", "-fsSL",
                "--max-filesize", "76966792", "--connect-timeout", "10",
                "--output", str(part), WARP_URL, timeout=180, cancel=cancel,
                error="Не удалось загрузить клиент MASQUE с pkg.cloudflareclient.com")
            if not verified(part):
                raise Failure("Неверная контрольная сумма клиента MASQUE")
            part.replace(package)
    pause(cancel)
    # Extract the two headless tools without executing package scripts.
    with tempfile.TemporaryDirectory(dir=bindir) as work:
        run("dpkg-deb", "--extract", str(package), work, timeout=90, cancel=cancel,
            error="Не удалось распаковать клиент MASQUE")
        for name in commands:
            (Path(work) / "bin" / name).replace(bindir / name)


class Backend:
    def __init__(self, mode, ip):
        self.mode, self.ip = mode, ip
        self.tunnel = TUNNELS[mode]
        self.daemon = None

    def guard(self, source):
        # A single atomic transaction keeps the default deny policy in place
        # across source changes, lost links and reconfiguration by warp-svc.
        forward = nat = ""
        if source is not None:
            source = address(source)
            out = f'iifname "eth0" oifname "{self.tunnel}" ip saddr {source}'
            back = f'iifname "{self.tunnel}" oifname "eth0" ip daddr {source}'
            forward = f"""
                {out} ct state {{ new, established, related }} counter accept
                {back} ct state {{ established, related }} counter accept
            """
            nat = f"{out} counter masquerade"
        run("nft", "-f", "-", data=f"""
add table inet awg_warp
delete table inet awg_warp
table inet awg_warp {{
    chain forward {{
        type filter hook forward priority -10; policy drop;
        {forward}
    }}
    chain nat {{
        type nat hook postrouting priority 90; policy accept;
        {nat}
    }}
}}
""", error="Не удалось применить правила пересылки WARP")

    def routes(self):
        # Only forwarded packets and explicitly tunnel-bound probes use this
        # table. The VPN transport and registration keep the Docker default.
        run("ip", "-4", "route", "replace", "table", TABLE, "unreachable", "default",
            "metric", "32760", "proto", "247")
        run("ip", "-4", "route", "replace", "table", TABLE, "default", "dev", self.tunnel,
            "metric", "10", "proto", "247")
        for priority, selectors in (
            ("220", ("to", str(NETWORK), "iif", self.tunnel, "lookup", "254")),
            ("221", ("iif", "eth0", "lookup", TABLE)),
            ("222", ("oif", self.tunnel, "lookup", TABLE)),
        ):
            rows = run("ip", "-4", "-N", "-d", "rule", "show", "pref", priority).strip()
            if not rows:
                run("ip", "-4", "rule", "add", "pref", priority, *selectors, "protocol", "247")
            elif len(rows.splitlines()) != 1 or "proto 247" not in rows:
                raise Failure("Конфликт правил маршрутизации WARP")

    def check(self, source, cancel):
        if self.daemon is not None and self.daemon.poll() is not None:
            raise Failure("Служба MASQUE остановилась")
        if run("cat", "/proc/sys/net/ipv4/ip_forward").strip() != "1":
            raise Failure("В контейнере отключена пересылка IPv4")
        self.routes()
        for target, origin, incoming, outgoing in (
            ("1.1.1.1", source, "eth0", self.tunnel),
            (source, "1.1.1.1", self.tunnel, "eth0"),
        ):
            rows = json.loads(run("ip", "-j", "-4", "route", "get", target, "from", origin, "iif", incoming))
            if len(rows) != 1 or rows[0].get("dev") != outgoing:
                raise Failure("Неверный маршрут через WARP")
        probe(self.tunnel, cancel)

    def wireguard(self, cancel, attempt):
        account = DATA / "wgcf-account.toml"
        saved = DATA / "wgcf-profile.conf"
        if not account.exists():
            if saved.exists():
                raise Failure("Файл регистрации wgcf утерян")
            pause(cancel)
            run("wgcf", "register", "--accept-tos", cwd=DATA, timeout=35, cancel=cancel,
                error="Не удалось зарегистрировать wgcf")
        if not account.is_file() or not account.stat().st_size:
            raise Failure("Не удалось прочитать регистрацию wgcf")
        # Rotate IPv4 endpoints on failure. Occasionally refresh the endpoint
        # and port using the same account. Keep the saved profile if API fails.
        if not saved.exists() or (attempt and attempt % 4 == 0):
            pause(cancel)
            with tempfile.TemporaryDirectory(dir=DATA) as work:
                candidate = Path(work) / "wgcf-profile.conf"
                try:
                    run("wgcf", "generate", "--config", str(account), "--profile", str(candidate),
                        "--keepalive", cwd=DATA, timeout=30, cancel=cancel,
                        error="Не удалось получить профиль wgcf")
                    fresh = profile(candidate)
                    if saved.exists() and profile(saved)[0] != fresh[0]:
                        raise Failure("Изменилась регистрация wgcf")
                    candidate.replace(saved)
                except Failure:
                    if not saved.exists():
                        raise
        pause(cancel)
        private, public, ip, host, port = profile(saved)
        endpoint = endpoint_ip(host, attempt, cancel)
        pause(cancel)
        run("ip", "link", "add", "dev", self.tunnel, "type", "wireguard",
            error="Не удалось создать интерфейс WireGuard в ядре Linux")
        # Never pass the key in argv, the environment or an error message.
        run("wg", "setconf", self.tunnel, "/dev/stdin", data=(
            f"[Interface]\nPrivateKey = {private}\n[Peer]\nPublicKey = {public}\n"
            f"Endpoint = {endpoint}:{port}\nAllowedIPs = 0.0.0.0/0\nPersistentKeepalive = 25\n"
        ), error="Не удалось применить профиль wgcf")
        run("ip", "-4", "address", "replace", ip, "dev", self.tunnel)
        pause(cancel)
        run("ip", "link", "set", "dev", self.tunnel, "mtu", "1280", "up")

    def masque(self, cancel):
        prepare_masque(cancel)
        pause(cancel)
        self.daemon = subprocess.Popen(
            ["/bin/warp-svc"], stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
        cli = ("warp-cli", "--accept-tos")
        for _ in range(20):
            pause(cancel)
            if self.daemon.poll() is not None:
                raise Failure("Не удалось запустить службу MASQUE")
            try:
                run(*cli, "status", timeout=2)
                break
            except Failure:
                pause(cancel, 0.5)
        else:
            raise Failure("Служба MASQUE не отвечает")
        # The marker follows the registration volume, even when the controller
        # or its own data volume is recreated. Never re-register on probe errors.
        registered = CLOUDFLARE / ".awg-registered"
        if not registered.exists():
            pause(cancel)
            if not (CLOUDFLARE / "reg.json").exists():
                run(*cli, "registration", "new", timeout=35, cancel=cancel,
                    error="Не удалось зарегистрировать MASQUE")
            registered.touch(mode=0o600)
        for command in (("mode", "warp"), ("tunnel", "protocol", "set", "MASQUE"), ("connect",)):
            pause(cancel)
            run(*cli, *command, timeout=10, cancel=cancel, error="Не удалось включить MASQUE")
        for _ in range(30):
            pause(cancel, 1)
            if self.daemon.poll() is not None:
                raise Failure("Служба MASQUE остановилась")
            try:
                if json.loads(run("ip", "-j", "-4", "address", "show", "dev", self.tunnel))[0]["addr_info"]:
                    return
            except (Failure, IndexError, KeyError):
                continue
        raise Failure("Не появился IPv4-интерфейс MASQUE")

    def start(self, cancel, attempt):
        if self.mode == "wgcf":
            self.wireguard(cancel, attempt)
        else:
            self.masque(cancel)

    def stop(self):
        if self.mode == "wgcf":
            with contextlib.suppress(Failure):
                run("ip", "link", "del", "dev", self.tunnel)
        elif self.daemon is not None:
            if self.daemon.poll() is None:
                with contextlib.suppress(Failure):
                    run("warp-cli", "--accept-tos", "disconnect", timeout=3)
                self.daemon.terminate()
                try:
                    self.daemon.wait(timeout=3)
                except subprocess.TimeoutExpired:
                    self.daemon.kill()
                    self.daemon.wait(timeout=2)
            self.daemon = None


class Controller:
    """One serialized worker. A cancelled request can never reopen the guard."""

    def __init__(self, backend):
        self.backend = backend
        self.cv = threading.Condition()
        self.cancel = threading.Event()
        self.source = None
        self.closing = False
        self.state, self.error = "off", ""

    def status(self):
        with self.cv:
            return {"mode": self.backend.mode, "ip": self.backend.ip,
                    "healthy": self.state == "connected", "state": self.state, "error": self.error}

    def switch(self, source):
        with self.cv:
            if self.source == source or self.closing:
                return
            if self.source is not None:
                self.cancel.set()
                self.backend.guard(None)
            self.cancel = threading.Event()
            self.source = source
            self.state, self.error = ("connecting" if source else "off"), ""
            self.cv.notify_all()

    def request(self, method, path, body):
        if method == "GET" and path == "/status":
            return 200, self.status()
        if method == "POST" and path == "/disconnect":
            self.switch(None)
        elif method == "POST" and path == "/connect":
            try:
                if not isinstance(body, dict) or body.get("accept") is not True:
                    raise ValueError
                source = address(body.get("source"))
                if source == self.backend.ip:
                    raise ValueError
            except ValueError:
                return 400, {"error": "Проверьте согласие на регистрацию и IPv4 контейнера AWG"}
            self.switch(source)
        else:
            return 404, {"error": "Неизвестный запрос"}
        return 200, self.status()

    def work(self):
        while True:
            with self.cv:
                self.cv.wait_for(lambda: self.source or self.closing)
                if self.closing:
                    return
                source, cancel = self.source, self.cancel
            attempt = 0
            while not cancel.is_set():
                try:
                    self.backend.start(cancel, attempt)
                    while True:
                        pause(cancel)
                        self.backend.check(source, cancel)
                        with self.cv:
                            pause(cancel)
                            self.backend.guard(source)
                            self.state, self.error = "connected", ""
                            self.cv.notify_all()
                        attempt = 0
                        pause(cancel, 10)
                except Cancelled:
                    break
                except Exception as exc:
                    with self.cv:
                        if cancel.is_set():
                            break
                        self.backend.guard(None)
                        self.state = "error"
                        self.error = str(exc) if isinstance(exc, Failure) else "Ошибка службы WARP"
                        self.cv.notify_all()
                finally:
                    self.backend.stop()
                cancel.wait(min(90, 5 * (2 ** min(attempt, 5))))
                attempt += 1

    def shutdown(self):
        with self.cv:
            self.switch(None)
            self.closing = True
            self.cv.notify_all()


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass  # Never log headers, bodies, or request targets.

    def handle_api(self):
        try:
            length = int(self.headers.get("Content-Length", "0"))
            if not 0 <= length <= 1024 or self.headers.get("Transfer-Encoding"):
                raise ValueError
            body = json.loads(self.rfile.read(length)) if length else {}
            code, result = self.server.controller.request(self.command, self.path, body)
        except (ValueError, RecursionError):
            code, result = 400, {"error": "Неверный запрос"}
        except Failure:
            code, result = 503, {"error": "Сбой правил пересылки WARP"}
            self.server.failed = True
        payload = json.dumps(result, ensure_ascii=False).encode("utf-8")
        self.send_response(code)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    do_GET = do_POST = handle_api


def main():
    os.umask(0o077)
    if os.getuid() != 0:
        raise SystemExit("Требуется root внутри изолированного контейнера")
    mode = os.environ.get("WARP_MODE")
    if mode not in TUNNELS:
        raise SystemExit("Задайте WARP_MODE=wgcf или masque")
    for folder in (DATA, SOCKET.parent):
        folder.mkdir(parents=True, exist_ok=True)
        folder.chmod(0o700)
    if mode == "masque":
        CLOUDFLARE.mkdir(exist_ok=True)
        CLOUDFLARE.chmod(0o700)
    backend = Backend(mode, own_ip())
    backend.guard(None)
    controller = Controller(backend)
    worker = threading.Thread(target=controller.work, daemon=True)
    stopping = threading.Event()
    for sig in (signal.SIGTERM, signal.SIGINT):
        signal.signal(sig, lambda *_: stopping.set())
    if SOCKET.is_socket():
        SOCKET.unlink()
    with socketserver.UnixStreamServer(str(SOCKET), Handler) as server:
        SOCKET.chmod(0o600)
        server.controller = controller
        server.failed = False
        server.timeout = 0.5
        Handler.timeout = 3
        worker.start()
        try:
            while not stopping.is_set():
                if server.failed or not worker.is_alive():
                    raise SystemExit("Сбой контроллера WARP")
                server.handle_request()
        finally:
            SOCKET.unlink(missing_ok=True)
            controller.shutdown()
            worker.join(timeout=8)


if __name__ == "__main__":
    main()
