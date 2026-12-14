"""Offline tests. Never call Docker, Linux networking commands or Cloudflare."""
import base64
import contextlib
import io
import json
import subprocess
import tempfile
import threading
import unittest
from pathlib import Path
from unittest.mock import Mock, patch

import gateway as gw


IP = "172.29.172.3"
SOURCE = "172.29.172.2"
REQUEST = {"accept": True, "source": SOURCE}


class MasquePackageTests(unittest.TestCase):
    def test_bad_download_never_extracted(self):
        with tempfile.TemporaryDirectory() as work:
            root = Path(work)
            def download(*args, **kwargs):
                self.assertEqual(args[0], "curl")
                Path(args[-2]).write_bytes(b"invalid")
            with patch.object(gw, "run", side_effect=download), self.assertRaises(gw.Failure):
                gw.prepare_masque(threading.Event(), root, root)
            self.assertFalse((root / gw.WARP_PACKAGE).exists())

    def test_package_cache_verified_and_reused(self):
        with tempfile.TemporaryDirectory() as work:
            root = Path(work)
            (root / gw.WARP_PACKAGE).write_bytes(b"bad cache")
            def command(*args, **kwargs):
                if args[0] == "curl":
                    self.assertEqual(args[-1], gw.WARP_URL)
                    Path(args[-2]).write_bytes(b"package")
                else:
                    self.assertEqual(args[0], "dpkg-deb")
                    folder = Path(args[-1]) / "bin"
                    folder.mkdir()
                    for name in ("warp-cli", "warp-svc"):
                        (folder / name).touch()
            digest = gw.hashlib.sha256(b"package").hexdigest()
            with patch.object(gw, "WARP_SHA256", digest), patch.object(gw, "run", side_effect=command) as run:
                gw.prepare_masque(threading.Event(), root, root)
                gw.prepare_masque(threading.Event(), root, root)
                (root / "warp-cli").unlink()
                gw.prepare_masque(threading.Event(), root, root)
                self.assertEqual([c.args[0] for c in run.call_args_list], ["curl", "dpkg-deb", "dpkg-deb"])


class ControllerTests(unittest.TestCase):
    def setUp(self):
        self.backend = Mock(mode="wgcf", ip=IP)
        self.ctrl = gw.Controller(self.backend)
        thread = threading.Thread(target=self.ctrl.work, daemon=True)
        thread.start()
        self.addCleanup(thread.join, 1)
        self.addCleanup(self.ctrl.shutdown)

    def wait(self, state):
        with self.ctrl.cv:
            self.assertTrue(self.ctrl.cv.wait_for(lambda: self.ctrl.state == state, timeout=1))
        return self.ctrl.status()

    def test_idle_and_invalid_requests_never_touch_service(self):
        for request in ({}, {"source": SOURCE}, {**REQUEST, "accept": 1},
                        {**REQUEST, "accept": False}, {**REQUEST, "source": IP},
                        {**REQUEST, "source": "172.29.172.1"}, {**REQUEST, "source": "8.8.8.8"},
                        {**REQUEST, "source": "172.29.172.2\naccept"}):
            self.assertEqual(self.ctrl.request("POST", "/connect", request)[0], 400)
        self.assertEqual(self.ctrl.request("GET", "/connect", {})[0], 404)
        self.assertEqual(self.ctrl.request("GET", "/status", {})[1]["state"], "off")
        self.ctrl.request("POST", "/disconnect", {})
        self.assertEqual(self.backend.mock_calls, [])

    def test_connect_async_idempotent_then_stop(self):
        checked = threading.Event()
        self.backend.check.side_effect = lambda *args: checked.wait(1)
        for _ in range(3):
            code, status = self.ctrl.request("POST", "/connect", REQUEST)
            self.assertEqual((code, status["state"]), (200, "connecting"))
        checked.set()
        self.assertTrue(self.wait("connected")["healthy"])
        self.backend.start.assert_called_once()
        self.backend.guard.assert_called_with(SOURCE)
        self.assertEqual(self.ctrl.request("POST", "/disconnect", {})[1]["state"], "off")
        self.backend.guard.assert_called_with(None)

    def test_failed_probe_keeps_forwarding_closed_without_details(self):
        self.backend.check.side_effect = RuntimeError("private account details")
        self.ctrl.request("POST", "/connect", REQUEST)
        status = self.wait("error")
        self.assertFalse(status["healthy"])
        self.assertTrue(status["error"])
        self.assertNotIn("private", json.dumps(status))
        self.backend.guard.assert_called_with(None)

    def test_cancel_during_probe_cannot_enable_forwarding(self):
        started, release, stopped = threading.Event(), threading.Event(), threading.Event()
        self.backend.check.side_effect = lambda *args: (started.set(), release.wait(1))
        self.backend.stop.side_effect = stopped.set
        self.ctrl.request("POST", "/connect", REQUEST)
        self.assertTrue(started.wait(1))
        self.ctrl.request("POST", "/disconnect", {})
        release.set()
        self.assertTrue(stopped.wait(1))
        self.assertTrue(all(call.args == (None,) for call in self.backend.guard.call_args_list))
        self.assertEqual(self.ctrl.status()["state"], "off")

    def test_source_change_withdraws_old_permissions_and_rechecks(self):
        self.ctrl.request("POST", "/connect", REQUEST)
        self.wait("connected")
        self.ctrl.request("POST", "/connect", {**REQUEST, "source": "172.29.172.4"})
        self.wait("connected")
        self.assertEqual([c.args[0] for c in self.backend.guard.call_args_list],
                         [SOURCE, None, "172.29.172.4"])

    def test_local_http_status_and_malformed_connect(self):
        for line, payload, expected in (
            (b"GET /status", b"", 200),
            (b"GET /disconnect", b"", 404),
            (b"POST /connect", b"false", 400),
            (b"POST /connect", b"{}", 400),
            (b"POST /connect", b"{", 400),
            (b"POST /connect", b"x" * 2048, 400),
        ):
            request = line + b" HTTP/1.1\r\nContent-Length: %d\r\n\r\n" % len(payload) + payload
            conn = Mock()
            conn.makefile.return_value = io.BytesIO(request)
            gw.Handler(conn, "", Mock(controller=self.ctrl))
            response = b"".join(c.args[0] for c in conn.sendall.call_args_list)
            self.assertIn(f"HTTP/1.0 {expected}".encode(), response)
            result = json.loads(response.partition(b"\r\n\r\n")[2])
            if expected == 200:
                self.assertEqual(result, {"mode": "wgcf", "ip": IP, "healthy": False,
                                          "state": "off", "error": ""})
        self.assertEqual(self.backend.mock_calls, [])


class NetworkTests(unittest.TestCase):
    def test_offline_start(self):
        for mode in ("wgcf", "masque"):
            with patch.object(gw, "run") as run, patch.object(gw.subprocess, "Popen") as popen:
                service = gw.Backend(mode, IP)
                service.guard(None)
                self.assertEqual(run.call_count, 1)
                self.assertEqual(run.call_args.args[0], "nft")
                self.assertIn("policy drop", run.call_args.kwargs["data"])
                self.assertNotIn("counter accept", run.call_args.kwargs["data"])
                self.assertNotIn("masquerade", run.call_args.kwargs["data"])
                popen.assert_not_called()

    def test_forward_guard_limits_both_directions(self):
        for mode, iface in (("masque", "CloudflareWARP"), ("wgcf", "wgcf0")):
            with patch.object(gw, "run") as run:
                gw.Backend(mode, IP).guard(SOURCE)
                rules = run.call_args.kwargs["data"]
                self.assertIn("policy drop", rules)
                self.assertIn(f'iifname "eth0" oifname "{iface}" ip saddr {SOURCE}', rules)
                self.assertIn(f'iifname "{iface}" oifname "eth0" ip daddr {SOURCE}', rules)
                self.assertIn("ct state { established, related }", rules)
                self.assertIn("masquerade", rules)
                self.assertNotIn('oifname "eth0" masquerade', rules)

    def test_only_exact_warp_trace_is_healthy(self):
        for value in ("warp=on", "warp=plus", "warp=off", "warp=online", "xwarp=plus", ""):
            with self.subTest(value=value), patch.object(gw, "run", return_value=f"ip=192.0.2.1\n{value}\n") as run:
                if value in ("warp=on", "warp=plus"):
                    gw.probe("wgcf0")
                else:
                    with self.assertRaises(gw.Failure):
                        gw.probe("wgcf0")
                self.assertIn("if!wgcf0", run.call_args.args)
                self.assertIn("https://1.1.1.1/cdn-cgi/trace", run.call_args.args)
                self.assertNotIn("-k", run.call_args.args)

    def test_command_error_does_not_echo_command_or_stderr(self):
        failed = subprocess.CalledProcessError(1, ["private"], stderr="private")
        with patch.object(gw.subprocess, "run", side_effect=failed):
            with self.assertRaises(gw.Failure) as raised:
                gw.run("example", data="private")
        self.assertNotIn("private", str(raised.exception))

    def test_disconnect_cancels_running_trace(self):
        cancel = threading.Event()
        def delayed(**kwargs):
            cancel.set()
            raise subprocess.TimeoutExpired("curl", kwargs["timeout"])
        with patch.object(gw.subprocess, "Popen") as popen:
            process = popen.return_value.__enter__.return_value
            process.poll.return_value = None
            process.communicate.side_effect = delayed
            with self.assertRaises(gw.Cancelled):
                gw.probe("wgcf0", cancel)
            process.kill.assert_called_once()

    def test_no_external_action_if_connection_cancelled_before_command(self):
        cancel = threading.Event()
        cancel.set()
        with patch.object(gw.subprocess, "Popen") as popen:
            with self.assertRaises(gw.Cancelled):
                gw.probe("wgcf0", cancel)
            popen.assert_not_called()

    def test_disabled_forwarding_is_not_healthy(self):
        with patch.object(gw, "run", return_value="0\n"), patch.object(gw, "probe") as probe:
            with self.assertRaises(gw.Failure):
                gw.Backend("wgcf", IP).check(SOURCE, threading.Event())
            probe.assert_not_called()

    def test_route_get_fails_closed_before_trace_on_direct_wan_or_wrong_return(self):
        for forward, reverse in (("eth0", "eth0"), ("wgcf0", "wgcf0"), ("wgcf0", "eth0")):
            service = gw.Backend("wgcf", IP)
            cancel = threading.Event()
            def fake(*args, **kwargs):
                if args[0] == "cat":
                    return "1\n"
                if "get" in args:
                    return json.dumps([{"dev": forward if args[-1] == "eth0" else reverse}])
                return ""
            with patch.object(gw, "run", side_effect=fake) as run, patch.object(gw, "probe") as probe:
                if forward == "wgcf0" and reverse == "eth0":
                    service.check(SOURCE, cancel)
                    probe.assert_called_once_with("wgcf0", cancel)
                else:
                    with self.assertRaises(gw.Failure):
                        service.check(SOURCE, cancel)
                    probe.assert_not_called()
                commands = [c.args for c in run.call_args_list]
                self.assertTrue(any("unreachable" in c and "default" in c for c in commands))
                self.assertTrue(any("oif" in c and "wgcf0" in c for c in commands))
                self.assertFalse(any("default" in c and "table" not in c for c in commands))

    def test_masque_reconnect_after_setup_failure_keeps_registration(self):
        with contextlib.ExitStack() as stack:
            folder = Path(stack.enter_context(tempfile.TemporaryDirectory()))
            stack.enter_context(patch.object(gw, "CLOUDFLARE", folder))
            stack.enter_context(patch.object(gw, "pause"))
            stack.enter_context(patch.object(gw, "prepare_masque"))
            daemon = stack.enter_context(patch.object(gw.subprocess, "Popen"))
            daemon.return_value.poll.return_value = None
            failure = True
            def fake(*args, **kwargs):
                nonlocal failure
                if args[-2:] == ("mode", "warp") and failure:
                    failure = False
                    raise gw.Failure("test")
                if "address" in args:
                    return '[{"addr_info": [{"local": "172.16.0.2"}]}]'
                return ""
            run = stack.enter_context(patch.object(gw, "run", side_effect=fake))
            service = gw.Backend("masque", IP)
            with self.assertRaises(gw.Failure):
                service.start(threading.Event(), 0)
            service.stop()
            service = gw.Backend("masque", IP)
            service.start(threading.Event(), 1)
            service.stop()
            cli = ("warp-cli", "--accept-tos")
            commands = [c.args for c in run.call_args_list]
            self.assertEqual(commands.count((*cli, "registration", "new")), 1)
            self.assertIn((*cli, "tunnel", "protocol", "set", "MASQUE"), commands)
            self.assertIn((*cli, "connect"), commands)
            self.assertEqual(commands.count((*cli, "disconnect")), 2)
            self.assertEqual(daemon.return_value.terminate.call_count, 2)

    @patch.object(gw, "prepare_masque")
    def test_masque_dead_daemon_cannot_register(self, prepare):
        with patch.object(gw.subprocess, "Popen") as daemon, patch.object(gw, "run") as run:
            daemon.return_value.poll.return_value = 1
            with self.assertRaises(gw.Failure):
                gw.Backend("masque", IP).start(threading.Event(), 0)
            prepare.assert_called_once()
            run.assert_not_called()

    def test_wgcf_bad_existing_account_is_not_overwritten(self):
        with tempfile.TemporaryDirectory() as work, patch.object(gw, "DATA", Path(work)):
            (Path(work) / "wgcf-account.toml").touch()
            with patch.object(gw, "run") as run, self.assertRaises(gw.Failure):
                gw.Backend("wgcf", IP).start(threading.Event(), 0)
            run.assert_not_called()

    def test_wgcf_reuses_private_account_and_profile(self):
        with tempfile.TemporaryDirectory() as work, patch.object(gw, "DATA", Path(work)):
            account = Path(work) / "wgcf-account.toml"
            private = base64.b64encode(b"p" * 32).decode()
            peer = base64.b64encode(b"k" * 32).decode()
            def fake(*args, **kwargs):
                if args[:2] == ("wgcf", "register"):
                    account.write_text("test account", encoding="ascii")
                if args[:2] == ("wgcf", "generate"):
                    Path(args[args.index("--profile") + 1]).write_text(
                        f"[Interface]\nPrivateKey = {private}\nAddress = 172.16.0.2/32\n"
                        f"Address = 2001:db8::1/128\n[Peer]\nPublicKey = {peer}\n"
                        "AllowedIPs = 0.0.0.0/0, ::/0\nEndpoint = 1.1.1.1:2408\n", encoding="ascii")
                return ""
            with patch.object(gw, "run", side_effect=fake) as run:
                for _ in range(2):
                    gw.Backend("wgcf", IP).wireguard(threading.Event(), 0)
                commands = [c.args for c in run.call_args_list]
                self.assertEqual(sum(c[:2] == ("wgcf", "register") for c in commands), 1)
                self.assertEqual(sum(c[:2] == ("wgcf", "generate") for c in commands), 1)
                self.assertNotIn(private, str(commands))
                self.assertIn(("wg", "setconf", "wgcf0", "/dev/stdin"), commands)


if __name__ == "__main__":
    unittest.main()
