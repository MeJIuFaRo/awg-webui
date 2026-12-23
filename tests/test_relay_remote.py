"""Exercise the embedded payload with fake systemd, nft, ip and procfs."""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import types
import unittest
from unittest.mock import patch


SCRIPT = Path(__file__).resolve().parents[1] / "app" / "relay_remote.sh"
SOURCE = SCRIPT.read_text().split("<<'PY'\n", 1)[1].rsplit("\nPY", 1)[0]
OWNER = "01" * 16
OTHER = "ab" * 16
TARGET = "192.168.10.32"


class RelayTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name).resolve()
        r = self.r = types.ModuleType("relay")
        r.SOURCE = SOURCE
        exec(compile(SOURCE, str(SCRIPT), "exec"), vars(r))
        compile(r.RUNTIME, "relay.py", "exec")
        r.BASE = root / "etc" / r.NAME
        r.BASE.parent.mkdir()
        r.PORTS, r.HELPER = r.BASE / "ports.json", r.BASE / "relay.py"
        r.UNIT = root / "system" / r.UNIT.name
        r.LINK = r.UNIT.parent / "multi-user.target.wants" / r.UNIT.name
        r.LINK.parent.mkdir(parents=True)
        r.STATE = root / "state.json"
        r.LEGACY = root / "ip_tables_names"
        r.IPV4 = root / "ipv4"
        self.links = []
        self.eth = self.add_interface(2, "eth0", "0")
        self.vpn = self.add_interface(5, "wg0", "1")
        self.forward = r.IPV4 / "ip_forward"
        self.forward.write_text("0")
        self.active = self.docker = self.occupied = self.local = False
        self.sockets = ""
        self.socket_queries = []
        self.other = []
        self.table = []
        self.batches = []
        self.fail = None
        r.run = self.command
        if os.name == "nt":
            # Windows may disallow symlinks for unprivileged test runners.
            link = r.LINK
            resolve = Path.resolve
            is_link = Path.is_symlink
            for name, func in (
                ("symlink_to", lambda path, target: path.write_text(str(target))),
                ("is_symlink", lambda path: path.exists() if path == link else is_link(path)),
                ("resolve", lambda path: Path(path.read_text()) if path == link else resolve(path)),
            ):
                mock = patch.object(Path, name, func)
                mock.start()
                self.addCleanup(mock.stop)

    def add_interface(self, index, name, forwarding):
        self.links.append({"ifindex": index, "ifname": name, "flags": ["UP"], "addr_info": [{}]})
        path = self.r.IPV4 / "conf" / name / "forwarding"
        path.parent.mkdir(parents=True)
        path.write_text(forwarding)
        return path

    def command(self, tool, *args, data=None, check=True):
        r = self.r
        if (tool, args[0]) == self.fail:
            self.fail = None
            raise subprocess.CalledProcessError(1, args)
        if tool == "ip":
            if "route" in args:
                return json.dumps([{"type": "local", "dev": "lo"}] if self.local else [{"dev": "eth0"}])
            return json.dumps(self.links)
        if tool == "ss":
            self.socket_queries.append(args)
            if args == ("-Huan",):
                return self.sockets
            return "occupied" if self.occupied else ""
        if tool == "nft" and args == ("-jns", "list", "ruleset"):
            return json.dumps({"nftables": self.table + self.other})
        if tool == "nft" and args == ("-f", "-"):
            self.batches.append(data)
            self.assertEqual(bool(self.table), data.startswith("delete table ip " + r.TABLE))
            self.table = []
            if "create table" in data:
                self.table = [{"table": {"family": "ip", "name": r.TABLE, "handle": len(self.batches)}},
                              {"rule": {"family": "ip", "table": r.TABLE, "chain": "prerouting",
                                        "expr": [{"counter": {"packets": 0, "bytes": 0}}]}}]
            return ""
        self.assertEqual(tool, "systemctl")
        if args[0] == "is-active":
            return "active" if self.docker else "inactive"
        if args[0] == "show":
            if not r.UNIT.exists():
                return "LoadState=not-found"
            status = "active" if self.active else "inactive"
            return f"LoadState=loaded\nFragmentPath={r.UNIT}\nActiveState={status}"
        if args[0] == "reload-or-restart":
            r.sync(r.read_ports())
            self.active = True
        elif args[0] == "stop":
            if self.active:
                r.sync({})
            self.active = False
        else:
            self.assertEqual(args, ("daemon-reload",))
        return ""

    def manage(self, action="apply", owner=OWNER, port="40000", target=TARGET, dest="51820"):
        return self.r.manage(action, owner, port, target, dest)

    def assert_clean(self):
        r = self.r
        for path in (r.STATE, r.BASE, r.UNIT, r.LINK):
            self.assertFalse(os.path.lexists(path), str(path))
        self.assertEqual(self.eth.read_text(), "0")
        self.assertEqual(self.vpn.read_text(), "1")
        self.assertEqual(self.forward.read_text(), "0")
        self.assertFalse(self.table or self.active)

    def test_validate_before_any_privileged_work(self):
        r = self.r
        for bad in (["bad"], ["stop", OWNER, "1", TARGET, "1"], ["apply", OWNER.upper() + "a", "1", TARGET, "1"],
                    ["apply", OTHER.upper(), "1", TARGET, "1"], ["apply", OWNER, "1;id", TARGET, "1"],
                    ["apply", OWNER, "0", TARGET, "65535"], ["check", OWNER, "01", TARGET, "65536"],
                    ["apply", OWNER, "1", "::1", "1"], ["apply", OWNER, "1", "0.0.0.0", "1"],
                    ["apply", OWNER, "1", "224.1.1.1", "1"], ["apply", OWNER, "1", TARGET, "65536"]):
            with self.subTest(bad=bad), self.assertRaisesRegex(r.Failure, "^invalid$"):
                r.main(bad)
        with self.assertRaisesRegex(r.Failure, "^loop$"):
            r.validate("1", OWNER, "127.0.0.2", "1")
        r.validate("65535", OWNER, TARGET, "1")
        self.assert_clean()

    def test_multiple_ports_reapply_remove_and_restore(self):
        r = self.r
        self.assertEqual(self.manage("check"), "missing")
        self.assertEqual(self.manage(), "active")
        self.assertEqual(self.eth.read_text(), "1")
        self.assertEqual(self.forward.read_text(), "0")
        self.table[1]["rule"]["expr"][0]["counter"]["packets"] = 20
        self.assertEqual(self.manage("check"), "active")
        self.assertEqual(self.manage(), "active")
        self.assertEqual(len(self.batches), 1)
        self.assertIn(f"fib daddr type local udp dport 40000 counter dnat to {TARGET}:51820", self.batches[0])
        self.assertIn(f"ct direction original ct status dnat ct original proto-dst 40000 ip daddr {TARGET} udp dport 51820 counter masquerade", self.batches[0])
        self.assertIn("iif 2 drop", self.batches[0])
        self.assertNotIn("iif 5 drop", self.batches[0])
        self.assertEqual(self.manage("apply", OTHER, "40001"), "active")
        for action in ("apply", "check", "remove"):
            with self.assertRaisesRegex(r.Failure, "^conflict$"):
                self.manage(action, OTHER)
        self.assertEqual(self.manage("remove"), "removed")
        self.assertEqual(self.manage("check"), "missing")
        self.assertEqual(self.manage("check", OTHER, "40001"), "active")
        self.assertEqual(self.eth.read_text(), "1")
        self.assertNotIn("40000", self.batches[-1])
        self.assertEqual(self.manage("remove", OTHER, "40001"), "removed")
        self.assertEqual(self.manage("remove"), "removed")
        self.assert_clean()

    def test_auto_arguments(self):
        args = ["apply", OWNER, "auto", TARGET, "51820"]
        for bad in (["check", *args[1:], "30000"], ["remove", *args[1:], "30000"],
                    ["apply", OWNER, "40000", TARGET, "51820", "30000"], args + ["30000", "30001"],
                    ["apply", "bad", "auto", TARGET, "51820"], ["apply", OWNER, "auto", TARGET, "0"]):
            with self.subTest(bad=bad), self.assertRaisesRegex(self.r.Failure, "^invalid$"):
                self.r.main(bad)
        for value in ("", "0", "01", "65536", "1,", ",1", "1,,2", "1;id", ",".join(["1"] * 32)):
            with self.subTest(value=value), self.assertRaisesRegex(self.r.Failure, "^invalid$"):
                self.r.main(args + [value])
        with patch.object(os, "geteuid", return_value=1000, create=True):
            for valid in (args, args + [",".join(map(str, range(1, 32)))], args + ["1,65535"]):
                with self.assertRaisesRegex(self.r.Failure, "^not_root$"):
                    self.r.main(valid)
        self.assert_clean()

    def test_auto_avoids_existing_relays_reservations_sockets_and_redirects(self):
        self.manage("apply", OTHER, "30000")
        self.sockets = ("UNCONN 0 0 0.0.0.0:30001 0.0.0.0:*\n"
                        "ESTAB 0 0 [::1]:30002 [::1]:30007")
        for number, action in ((30003, "redirect"), (30004, "tproxy"), (30005, "dnat"), (30007, "dnat")):
            payload = {"protocol": "tcp" if number == 30007 else "udp", "field": "dport"}
            match = {"op": "==", "left": {"payload": payload}, "right": number}
            self.other.append({"rule": {"family": "inet", "table": "nat", "chain": "prerouting",
                                        "expr": [{"match": match}, {action: {"port": 5555}}]}})
        with patch("secrets.choice", side_effect=min):
            status = self.r.manage("apply", OWNER, "auto", TARGET, "51820", ["30006"])
        self.assertEqual(status, "active:30007")
        self.assertEqual(self.manage("check", OTHER, "30000"), "active")
        self.assertEqual(self.manage("remove", port="auto"), "removed")
        self.assertEqual(self.manage("check", OTHER, "30000"), "active")
        self.assertEqual(self.manage("remove", OTHER, "30000"), "removed")
        self.assert_clean()

    def test_auto_recovers_after_lost_reply_and_respects_bounds(self):
        for choose, port in ((min, "30000"), (max, "49999")):
            with self.subTest(port=port), patch("secrets.choice", side_effect=choose) as draw:
                self.assertEqual(self.manage("check", port="auto"), "missing")
                self.assertEqual(self.manage("apply", port="auto"), "active:" + port)
                self.assertEqual(self.manage("apply", port="auto"), "active:" + port)
                self.assertEqual(self.manage("check", port="auto"), "active:" + port)
                self.assertEqual(self.manage("check", port=port), "active")
                self.assertEqual(self.manage("check", OTHER, "auto"), "missing")
                self.assertEqual(self.manage("remove", OTHER, "auto"), "removed")
                self.assertEqual(self.r.read_ports(), {port: [OWNER, TARGET, "51820"]})
                self.table.clear()
                self.assertEqual(self.manage("check", port="auto"), "inactive:" + port)
                self.assertEqual(self.manage("apply", port="auto"), "active:" + port)
                self.assertEqual(self.manage("remove", port="auto"), "removed")
                self.assertEqual(self.manage("remove", port="auto"), "removed")
                draw.assert_called_once()
                self.assert_clean()

    def test_auto_refuses_mismatched_target_or_ambiguous_owner(self):
        self.manage()
        for action in ("apply", "check", "remove"):
            for changes in ({"dest": "1"}, {"target": "192.168.10.31"}):
                with self.assertRaisesRegex(self.r.Failure, "^conflict$"):
                    self.manage(action, port="auto", **changes)
        self.assertEqual(len(self.batches), 1)
        self.manage(port="40001")
        for action in ("apply", "check", "remove"):
            with self.assertRaisesRegex(self.r.Failure, "^conflict$"):
                self.manage(action, port="auto")
        self.assertEqual(len(self.batches), 2)

    def test_auto_exhaustion_uses_one_socket_listing(self):
        self.sockets = "\n".join(f"UNCONN 0 0 *:{number} *:*" for number in range(30000, 50000))
        with self.assertRaisesRegex(self.r.Failure, "^no_free_port$"):
            self.manage(port="auto")
        self.assertEqual(self.socket_queries, [("-Huan",)])
        self.sockets = ""
        self.other = [{"rule": {"family": "ip", "table": "nat", "chain": "prerouting",
                                "expr": [{"dnat": {"addr": TARGET}}]}}]
        with self.assertRaisesRegex(self.r.Failure, "^no_free_port$"):
            self.manage(port="auto")
        self.assert_clean()

    def test_auto_rechecks_socket_before_install(self):
        self.occupied = True
        with self.assertRaisesRegex(self.r.Failure, "^port_busy$"):
            self.manage(port="auto")
        self.assert_clean()

    def test_refuse_socket_redirect_firewall_and_loop(self):
        for attr, code in (("occupied", "port_busy"), ("docker", "firewall"), ("local", "loop")):
            setattr(self, attr, True)
            with self.assertRaisesRegex(self.r.Failure, code):
                self.manage()
            setattr(self, attr, False)
        self.other = [{"chain": {"family": "inet", "table": "filter", "name": "forward", "hook": "forward"}}]
        with self.assertRaisesRegex(self.r.Failure, "firewall"):
            self.manage()
        self.other = [{"rule": {"family": "ip", "table": "nat", "chain": "prerouting",
                                "expr": [{"dnat": {"addr": TARGET}}]}}]
        with self.assertRaisesRegex(self.r.Failure, "port_busy"):
            self.manage()
        self.assert_clean()

    def test_refuse_foreign_files_or_edited_table(self):
        r = self.r
        r.UNIT.write_text("third party")
        with self.assertRaisesRegex(r.Failure, "conflict"):
            self.manage()
        self.assertEqual(r.UNIT.read_text(), "third party")
        r.UNIT.unlink()
        self.manage()
        self.table.append({"rule": {"family": "ip", "table": r.TABLE, "expr": [{"accept": None}]}})
        with self.assertRaisesRegex(r.Failure, "conflict"):
            self.manage("remove")
        self.assertEqual(len(self.batches), 1)
        self.assertTrue(r.UNIT.exists())

    def test_check_drift_repair_and_external_forwarding(self):
        self.manage()
        self.table.clear()
        self.assertEqual(self.manage("check"), "inactive")
        self.assertEqual(self.manage(), "active")
        self.assertEqual(self.manage("check", dest="4444"), "inactive")
        self.forward.write_text("1")
        self.docker = True
        self.assertEqual(self.manage("remove"), "removed")
        self.assertEqual(self.eth.read_text(), "1")
        self.assertEqual(self.forward.read_text(), "1")

    def test_partial_removal_does_not_reenable_stopped_service(self):
        self.manage()
        self.manage("apply", OTHER, "40001")
        self.command("systemctl", "stop")
        self.r.LINK.unlink()
        self.assertEqual(self.manage("remove"), "removed")
        self.assertFalse(self.active or self.r.LINK.exists() or self.table)
        self.assertEqual(self.manage("check", OTHER, "40001"), "inactive")
        self.assertEqual(self.manage("remove", OTHER, "40001"), "removed")
        self.assert_clean()

    def test_conflicting_redirect_and_empty_forward_chain(self):
        self.other = [{"chain": {"family": "inet", "table": "filter", "hook": "forward",
                                 "name": "forward", "policy": "accept"}}]
        match = {"op": "==", "left": {"payload": {"protocol": "udp", "field": "dport"}}, "right": 40000}
        self.other.append({"rule": {"family": "ip", "table": "nat", "chain": "prerouting",
                                    "expr": [{"match": match}, {"redirect": {"port": 5555}}]}})
        with self.assertRaisesRegex(self.r.Failure, "port_busy"):
            self.manage()
        match["right"] = 40001
        self.assertEqual(self.manage(), "active")
        self.assertEqual(self.manage("remove"), "removed")
        self.assert_clean()

    def test_stdin_contract_rejects_malformed_arguments(self):
        if os.name == "nt":
            # Run the identical isolated Python entry point without a POSIX shell.
            wrapper = SCRIPT.read_text().split(" -c '", 1)[1].split("' \"$@\"", 1)[0]
            command, source = [sys.executable, "-I", "-c", wrapper], SOURCE
        else:
            command, source = ["/bin/sh", "-s", "--"], SCRIPT.read_text()
        result = subprocess.run(command + ["check", OWNER, "65536", TARGET, "1"],
                                input=source, text=True, capture_output=True)
        self.assertEqual(result.returncode, 1)
        self.assertEqual(result.stdout, "invalid\n")

    def test_require_root_and_nft_without_installing_packages(self):
        args = ["apply", OWNER, "40000", TARGET, "1"]
        with patch.object(os, "geteuid", return_value=1000, create=True):
            with self.assertRaisesRegex(self.r.Failure, "^not_root$"):
                self.r.main(args)
        with patch.object(os, "geteuid", return_value=0, create=True), patch.object(self.r.shutil, "which", return_value=None):
            with self.assertRaisesRegex(self.r.Failure, "^nft_missing$"):
                self.r.main(args)
        self.assert_clean()

    def test_record_rollback_failure(self):
        def broken_reload(tool, *args, **kwargs):
            if tool == "systemctl" and args[0] == "daemon-reload":
                raise OSError("daemon unavailable")
            return self.command(tool, *args, **kwargs)

        self.r.run = broken_reload
        with self.assertRaisesRegex(self.r.Failure, "^rollback_failed$"):
            self.manage()
        self.assert_clean()

    def test_rollback_failed_first_install_and_existing_update(self):
        for command in (("systemctl", "daemon-reload"), ("nft", "-f")):
            self.fail = command
            with self.assertRaises(subprocess.CalledProcessError):
                self.manage()
            self.assert_clean()
        self.manage()
        self.fail = ("nft", "-f")
        with self.assertRaises(subprocess.CalledProcessError):
            self.manage("apply", OTHER, "40001")
        self.assertEqual(self.manage("check"), "active")
        self.assertEqual(self.manage("check", OTHER, "40001"), "missing")
        self.fail = ("nft", "-f")
        with self.assertRaises(subprocess.CalledProcessError):
            self.manage("remove")
        self.assertEqual(self.manage("check"), "active")
        self.manage("remove")
        self.assert_clean()

    def test_state_write_failure_reverts_live_changes(self):
        r = self.r
        write = r.write

        def fail_state(path, *args):
            if path == r.STATE:
                raise OSError("no space")
            write(path, *args)

        r.write = fail_state
        with self.assertRaises(OSError):
            self.manage()
        self.assert_clean()


if __name__ == "__main__":
    unittest.main()
