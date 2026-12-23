#!/bin/sh
# Sent on stdin. The boot service receives only the runtime portion below.
set -eu
export PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C
if [ ! -x /usr/bin/python3 ]; then echo unsupported; exit 1; fi
exec /usr/bin/python3 -I -c 'import sys
SOURCE = sys.stdin.read()
if sys.version_info < (3, 8):
    print("unsupported")
    sys.exit(1)
exec(SOURCE)' "$@" <<'PY'
import hashlib
import ipaddress
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile

NAME = "awg-webui-relay"
TABLE = "awg_webui_relay"
BASE = Path("/etc") / NAME
PORTS = BASE / "ports.json"
STATE = Path("/run") / (NAME + ".json")
IPV4 = Path("/proc/sys/net/ipv4")
LEGACY = Path("/proc/net/ip_tables_names")


class Failure(Exception):
    pass


def require(condition, reason="conflict"):
    if not condition:
        raise Failure(reason)


def validate(port, owner, target, dest):
    require(re.fullmatch("[a-f0-9]{32}", owner), "invalid")
    for number in (port, dest):
        require(re.fullmatch("[1-9][0-9]{0,4}", number) and int(number) <= 65535, "invalid")
    try:
        addr = ipaddress.IPv4Address(target)
    except ValueError:
        raise Failure("invalid")
    require(str(addr) == target and 0 < addr.packed[0] < 224 and not addr.is_link_local, "invalid")
    require(not addr.is_loopback, "loop")


def run(*args, data=None, check=True):
    result = subprocess.run(args, input=data, text=True, stdout=subprocess.PIPE, check=check)
    return result.stdout.strip()


def write(path, text, mode=0o600):
    with tempfile.NamedTemporaryFile(dir=path.parent, mode="w", delete=False) as tmp:
        try:
            tmp.write(text)
            tmp.close()
            os.chmod(tmp.name, mode)
            os.replace(tmp.name, path)
        finally:
            Path(tmp.name).unlink(missing_ok=True)


def read_ports():
    ports = json.loads(PORTS.read_text())
    require(isinstance(ports, dict) and ports)
    for port, entry in ports.items():
        validate(port, *entry)
    return ports


def inspect():
    # Hash only our own stateless objects. A replaced or edited table is never flushed.
    own, other = [], []
    for record in json.loads(run("nft", "-jns", "list", "ruleset"))["nftables"]:
        kind, obj = next(iter(record.items()))
        if obj.get("family") not in ("ip", "inet"):
            continue
        name = obj.get("name" if kind == "table" else "table")
        if obj["family"] == "ip" and name == TABLE:
            for expr in obj.get("expr", []):
                if isinstance(expr.get("counter"), dict):
                    expr["counter"] = None
            own.append(record)
        else:
            other.append((kind, obj))
    digest = hashlib.sha256(json.dumps(own, sort_keys=True).encode()).hexdigest() if own else None
    return digest, other


def snapshot():
    digest, other = inspect()
    require(not STATE.is_symlink())
    state = json.loads(STATE.read_text()) if STATE.exists() else {}
    require(not digest or digest == state.get("digest"))
    return state, digest, other


def redirects(rule, ports):
    if not any(set(expr) & {"dnat", "redirect", "tproxy"} for expr in rule):
        return False
    # Unknown sets/maps and ranges are treated as potential conflicts.
    for expr in rule:
        match = expr.get("match", {})
        if match.get("op") != "==":
            continue
        if not isinstance(match["left"], dict):
            continue
        payload = match["left"].get("payload", {})
        if payload.get("protocol") == "tcp":
            return False
        if payload.get("field") == "dport" and isinstance(match["right"], int):
            return str(match["right"]) in ports
    return True


def preflight(ports, other):
    for port, (_, target, _) in ports.items():
        require(not run("ss", "-Huan", "sport", "=", ":" + port), "port_busy")
        routes = json.loads(run("ip", "-j", "-4", "route", "get", target, check=False) or "[]")
        require(routes, "no_route")
        route = routes[0]
        require(route.get("type") != "local" and route.get("dev") != "lo", "loop")
        require(route.get("type", "unicast") == "unicast" and route.get("dev"), "no_route")
    require(run("systemctl", "is-active", "docker.service", check=False) != "active", "firewall")
    require(not LEGACY.exists() or not ({"filter", "nat"} & set(LEGACY.read_text().split())), "firewall")
    populated = {(obj["family"], obj["table"], obj["chain"]) for kind, obj in other if kind == "rule"}
    for kind, obj in other:
        if kind == "chain":
            require(not obj["name"].lower().startswith("ufw-"), "firewall")
            if obj.get("hook") == "forward":
                key = (obj["family"], obj["table"], obj["name"])
                require(obj.get("policy") == "accept" and key not in populated, "firewall")
        if kind == "rule":
            require(not redirects(obj["expr"], ports), "port_busy")


def interfaces(up=True):
    result = {}
    args = ("-4", "addr", "show", "up") if up else ("link", "show")
    for link in json.loads(run("ip", "-j", *args)):
        name = link["ifname"]
        if "LOOPBACK" in link["flags"] or (up and not link.get("addr_info")):
            continue
        require(name not in ("all", "default", ".", "..") and "/" not in name)
        path = IPV4 / "conf" / name / "forwarding"
        if up or path.exists():
            result[int(link["ifindex"])] = path
    return result


def rules(ports, guarded, replace):
    table = "ip " + TABLE
    batch = [f"delete table {table}"] if replace else []
    if ports:
        batch += [f"create table {table}",
                  f"add chain {table} prerouting {{ type nat hook prerouting priority -101; policy accept; }}",
                  f"add chain {table} postrouting {{ type nat hook postrouting priority 99; policy accept; }}"]
        if guarded:
            batch.append(f"add chain {table} relay_forward {{ type filter hook forward priority -1; policy accept; }}")
        for port, (owner, target, dest) in ports.items():
            flow = f"ct status dnat ct original proto-dst {port}"
            batch += [f'add rule {table} prerouting fib daddr type local udp dport {port} counter dnat to {target}:{dest} comment "{owner}"',
                      f"add rule {table} postrouting ct direction original {flow} ip daddr {target} udp dport {dest} counter masquerade"]
            if guarded:
                batch.append(f"add rule {table} relay_forward meta l4proto udp {flow} ct reply ip saddr {target} ct reply proto-src {dest} accept")
        for index in guarded:
            batch.append(f"add rule {table} relay_forward iif {int(index)} drop")
    return "\n".join(batch) + "\n"


def sync(ports):
    state, present, other = snapshot()
    shrinking = present and len(ports) < len(state["ports"]) and all(
        state["ports"].get(p) == item for p, item in ports.items())
    if ports and not shrinking:
        preflight(ports, other)
    if not ports and not state:
        return
    links = interfaces(up=False)
    # Never toggle ip_forward: doing so resets kernel defaults on unrelated
    # interfaces. Only enable ingress forwarding behind a relay-only guard.
    guarded = {i for i, path in links.items() if state.get("guarded", {}).get(str(i)) == path.parent.name}
    global_mode = (IPV4 / "ip_forward").read_text().strip()
    original = state.get("original", global_mode)
    enable = set()
    if ports and not shrinking:
        up = interfaces()
        require(up and all(links.get(i) == path for i, path in up.items()), "no_route")
        enable = {i for i, path in up.items() if path.read_text().strip() == "0"}
        guarded |= enable
    changed = {}
    committed = False
    try:
        if not ports and (global_mode == "0" or original == "1"):
            for index in guarded:
                if links[index].read_text().strip() == "1":
                    changed[links[index]] = "1"
                    links[index].write_text("0")
        if ports or present:
            run("nft", "-f", "-", data=rules(ports, sorted(guarded), present))
            committed = True
        if ports:
            digest, _ = inspect()
            require(digest, "apply_failed")
            for index in enable:
                changed[links[index]] = "0"
                links[index].write_text("1")
            saved = {str(i): links[i].parent.name for i in sorted(guarded)}
            write(STATE, json.dumps(dict(digest=digest, ports=ports, guarded=saved, original=original)))
        else:
            STATE.unlink(missing_ok=True)
    except Exception:
        try:
            if ports:
                for path, old in changed.items():
                    path.write_text(old)
            if committed:
                old_ports = state["ports"] if present else {}
                run("nft", "-f", "-", data=rules(old_ports, state.get("guarded", []), bool(ports)))
                if present:
                    state["digest"] = inspect()[0]
                    write(STATE, json.dumps(state))
            if not ports:
                for path, old in changed.items():
                    path.write_text(old)
        except Exception:
            raise Failure("rollback_failed")
        raise


if "SOURCE" not in globals():
    sync(read_ports() if sys.argv[1] == "start" else {})
    sys.exit(0)


# Management (only sent over SSH).
import secrets

AUTO_PORTS = range(30000, 50000)
HELPER = BASE / "relay.py"
RUNTIME = SOURCE.split("# Management (only sent over SSH).")[0]
UNIT = Path("/etc/systemd/system") / (NAME + ".service")
LINK = UNIT.parent / "multi-user.target.wants" / UNIT.name
SERVICE = f"""[Unit]
Description=AWG WebUI Cascade UDP relay
Wants=network-online.target
After=network-online.target nftables.service ufw.service docker.service

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/bin/python3 -I {HELPER} start
ExecReload=/usr/bin/python3 -I {HELPER} start
ExecStop=/usr/bin/python3 -I {HELPER} stop

[Install]
WantedBy=multi-user.target
"""


def current():
    for path in (BASE, HELPER, PORTS, UNIT):
        require(not path.is_symlink())
    info = run("systemctl", "show", "-p", "LoadState,FragmentPath,DropInPaths,ActiveState", UNIT.name, check=False)
    props = dict(line.split("=", 1) for line in info.splitlines() if "=" in line)
    require(not props.get("DropInPaths"))
    if not BASE.exists():
        require(not UNIT.exists() and not os.path.lexists(LINK) and props.get("LoadState") == "not-found")
        require(not STATE.exists())
        return {}, False
    require(set(BASE.iterdir()) == {HELPER, PORTS} and HELPER.read_text() == RUNTIME and UNIT.read_text() == SERVICE)
    require(props.get("FragmentPath") == str(UNIT) and props["LoadState"] == "loaded")
    require(not os.path.lexists(LINK) or (LINK.is_symlink() and LINK.resolve() == UNIT))
    return read_ports(), props["ActiveState"] == "active"


def install(ports, enabled=True):
    reload = not UNIT.exists() or LINK.exists() != enabled
    BASE.mkdir(mode=0o700, exist_ok=True)
    if not HELPER.exists():
        write(HELPER, RUNTIME)
    if not UNIT.exists():
        write(UNIT, SERVICE, 0o644)
    write(PORTS, json.dumps(ports, indent=2) + "\n")
    if enabled and not LINK.exists():
        LINK.symlink_to(UNIT)
    if not enabled:
        LINK.unlink(missing_ok=True)
    if reload:
        run("systemctl", "daemon-reload")


def uninstall():
    for path in (LINK, UNIT, PORTS, HELPER):
        path.unlink(missing_ok=True)
    if BASE.exists():
        BASE.rmdir()
    run("systemctl", "daemon-reload")


def choose_port(before, other, reserved):
    busy = set(before).union(reserved)
    # One listing for the whole range. preflight rechecks the selected socket.
    for line in run("ss", "-Huan").splitlines():
        fields = line.split()
        require(len(fields) >= 5 and ":" in fields[-2], "unsupported")
        busy.add(fields[-2].rsplit(":", 1)[1])  # local endpoint, not the peer
    for kind, obj in other:
        if kind != "rule":
            continue
        rule = obj["expr"]
        # A redirect matching even an empty port set blocks the entire range.
        # Use the runtime predicate for exact matches too, once per rule value.
        require(not redirects(rule, ()), "no_free_port")
        for expr in rule:
            value = expr.get("match", {}).get("right")
            if isinstance(value, int) and redirects(rule, (str(value),)):
                busy.add(str(value))
                break
    free = [port for port in map(str, AUTO_PORTS) if port not in busy]
    require(free, "no_free_port")
    return secrets.choice(free)


def manage(action, owner, port, target, dest, reserved=()):
    before, active = current()
    state, digest, other = snapshot()
    require(not state or state["ports"] == before)
    entry = [owner, target, dest]
    suffix = ""
    if port == "auto":
        # SSH may have disconnected after installation but before the reply.
        owned = [p for p, item in before.items() if item[0] == owner]
        if owned:
            require(len(owned) == 1)
            port = owned[0]
            require(int(port) in AUTO_PORTS and before[port] == entry)
        elif action == "apply":
            port = choose_port(before, other, reserved)
        else:
            return "missing" if action == "check" else "removed"
        suffix = ":" + port
    require(port not in before or before[port][0] == owner)
    if action == "check" and port not in before:
        return "missing"
    if (action != "remove" and active and LINK.exists() and digest
            and state["ports"] == before and before.get(port) == entry):
        preflight({port: entry}, other)
        links = interfaces()
        if links and all(p.read_text().strip() == "1" for p in links.values()):
            return "active" + suffix
    if action == "check":
        return "inactive" + suffix
    after = before.copy()
    if action == "apply":
        after[port] = entry
        preflight(after, other)
    elif not after.pop(port, None):
        return "removed"
    enabled = LINK.exists()
    try:
        if after:
            install(after, enabled or action == "apply")
            if action == "remove" and not active and not state:
                return "removed"
            run("systemctl", "reload-or-restart", UNIT.name)
            updated, digest, _ = snapshot()
            require(digest and updated["ports"] == after)
        else:
            run("systemctl", "stop", UNIT.name)
            if STATE.exists():
                sync({})
            uninstall()
    except Exception:
        try:
            if before:
                install(before, enabled)
                if active:
                    run("systemctl", "reload-or-restart", UNIT.name)
                elif not state:
                    run("systemctl", "stop", UNIT.name)
            else:
                run("systemctl", "stop", UNIT.name, check=False)
                sync({})
                uninstall()
        except Exception:
            raise Failure("rollback_failed")
        raise
    return "active" + suffix if action == "apply" else "removed"


def main(args):
    require(len(args) in (5, 6) and args[0] in ("apply", "check", "remove"), "invalid")
    action, owner, port, target, dest = args[:5]
    validate(str(AUTO_PORTS.start) if port == "auto" else port, owner, target, dest)
    reserved = ()
    if len(args) == 6:
        require(action == "apply" and port == "auto", "invalid")
        reserved = args[5].split(",")
        require(len(reserved) <= 31, "invalid")
        for number in reserved:
            validate(number, owner, target, dest)
    require(os.geteuid() == 0, "not_root")
    require(shutil.which("nft"), "nft_missing")
    require(Path("/run/systemd/system").is_dir()
            and all(shutil.which(tool) for tool in ("systemctl", "ip", "ss")), "unsupported")
    import fcntl
    # Stable directory lock: no stale lock file or unlink race after last removal.
    lock = os.open(UNIT.parent, os.O_RDONLY)
    try:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        raise Failure("busy")
    try:
        return manage(action, owner, port, target, dest, reserved)
    finally:
        os.close(lock)


if __name__ == "__main__":
    try:
        print(main(sys.argv[1:]))
    except Failure as err:
        print(err)
        sys.exit(1)
    except Exception:
        print("remove_failed" if sys.argv[1:2] == ["remove"] else "apply_failed")
        sys.exit(1)
PY
