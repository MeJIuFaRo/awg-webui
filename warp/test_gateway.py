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
from unittest.mock import Mock, call, patch

import gateway as gw


IP = "172.29.172.3"
SOURCE = "172.29.172.2"
REQUEST = {"accept": True, "source": SOURCE}


class LoggingTests(unittest.TestCase):
    def setUp(self):
        stack = contextlib.ExitStack()
        self.addCleanup(stack.close)
        self.path = Path(stack.enter_context(tempfile.TemporaryDirectory())) / "levels.json"
        self.logger = gw.GatewayLog(self.path)
        stack.enter_context(patch.object(gw, "LOG", self.logger))
        self.clock = stack.enter_context(patch.object(gw.time, "monotonic", return_value=1))
        self.output = stack.enter_context(contextlib.redirect_stderr(io.StringIO()))

    def set_levels(self, *levels):
        self.path.write_text(json.dumps({"levels": levels}), encoding="ascii")
        self.clock.return_value += 1

    def test_exact_level_selection_reloads_and_accepts_empty_set(self):
        def emit():
            for level in ("DEBUG", "INFO", "WARNING", "ERROR"):
                self.logger.write(level, "example")

        emit()
        self.set_levels("INFO", "DEBUG")
        emit()
        self.set_levels()
        emit()
        self.assertEqual(self.output.getvalue().splitlines(), [
            "WARNING example", "ERROR example", "DEBUG example", "INFO example",
        ])

    def test_invalid_settings_use_defaults_without_echoing_file(self):
        for invalid in (b'{"levels":["INFO","private"]}', b'{"levels":[true]}', b'{"levels":"INFO"}',
                        b'{"levels":[],"private":1}', b'["INFO"]', b'\xff', b' ' * 1025):
            with self.subTest(invalid=invalid[:80]):
                self.set_levels("INFO")
                self.assertTrue(self.logger.enabled("INFO"))
                self.path.write_bytes(invalid)
                self.clock.return_value += 1
                self.assertFalse(self.logger.enabled("INFO"))
                self.assertTrue(self.logger.enabled("ERROR"))
        self.assertEqual(self.output.getvalue(), "")

    def test_idle_status_is_rate_limited_and_never_touches_a_backend(self):
        backends = {mode: Mock() for mode in gw.TUNNELS}
        controller = gw.Controller(IP, backends)
        controller.report()
        self.set_levels("DEBUG")
        controller.report()
        controller.report()
        self.clock.return_value += gw.STATUS_LOG_INTERVAL
        controller.report()
        self.set_levels()
        controller.report()
        self.set_levels("DEBUG")
        controller.report()
        self.assertEqual(self.output.getvalue().splitlines(), [
            "DEBUG WARP status requested=off active=direct wgcf=off masque=off",
        ] * 3)
        self.assertTrue(all(not backend.mock_calls for backend in backends.values()))

    def test_wgcf_health_log_uses_real_checks_without_raw_command_output(self):
        self.set_levels("DEBUG")
        service = gw.Backend("wgcf")
        def fake(*args, **kwargs):
            if args[0] == "cat":
                return "1\n"
            if args[0] == "curl":
                return "warp=on\nip=198.51.100.1\nsecret=private"
            if "get" in args:
                return json.dumps([{"dev": "wgcf0" if args[-1] == "eth0" else "eth0", "src": SOURCE}])
            return ""
        with patch.object(gw, "run", side_effect=fake):
            service.check(SOURCE, threading.Event())
        self.assertEqual(self.output.getvalue(),
                         "DEBUG WARP wgcf health check result=ok stage=cloudflare_trace masque_daemon=unused duration_ms=0\n")

    def test_masque_health_log_reports_a_dead_daemon_without_raw_output(self):
        self.set_levels("DEBUG")
        service = gw.Backend("masque")
        service.daemon = Mock(poll=Mock(return_value=139))
        with patch.object(gw, "run") as run, self.assertRaises(gw.Failure):
            service.check(SOURCE, threading.Event())
        run.assert_not_called()
        self.assertEqual(self.output.getvalue(),
                         "DEBUG WARP masque health check result=failed stage=daemon "
                         "masque_daemon=exited(139) duration_ms=0\n")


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
        self.backend, self.masque = Mock(), Mock()
        self.calls = Mock()
        self.calls.attach_mock(self.backend, "wgcf")
        self.calls.attach_mock(self.masque, "masque")
        self.ctrl = gw.Controller(IP, {"wgcf": self.backend, "masque": self.masque})
        self.worker = threading.Thread(target=self.ctrl.work, daemon=True)
        self.worker.start()
        self.addCleanup(self.worker.join, 1)
        self.addCleanup(self.ctrl.shutdown)

    def wait(self, mode, state):
        with self.ctrl.cv:
            self.assertTrue(self.ctrl.cv.wait_for(lambda: self.ctrl.states[mode][0] == state, timeout=2))
        return self.ctrl.status()

    def test_idle_and_invalid_requests_never_touch_service(self):
        for request in ({}, {"source": SOURCE}, {**REQUEST, "accept": 1},
                        {**REQUEST, "accept": False}, {**REQUEST, "source": IP},
                        {**REQUEST, "source": "172.29.172.1"}, {**REQUEST, "source": "8.8.8.8"},
                        {**REQUEST, "source": "172.29.172.2\naccept"}):
            self.assertEqual(self.ctrl.request("POST", "/connect", request)[0], 400)
        self.assertEqual(self.ctrl.request("GET", "/connect", {})[0], 404)
        self.assertEqual(self.ctrl.request("GET", "/status", {})[1]["active"], "direct")
        self.ctrl.request("POST", "/disconnect", {})
        self.assertEqual(self.calls.mock_calls, [])

    def test_connect_async_idempotent_then_stop(self):
        checked = threading.Event()
        self.backend.check.side_effect = lambda *args: checked.wait(1)
        for _ in range(3):
            code, status = self.ctrl.request("POST", "/connect", REQUEST)
            self.assertEqual((code, status["wgcf"]["state"]), (200, "connecting"))
        checked.set()
        status = self.wait("wgcf", "connected")
        self.assertEqual(status["active"], "wgcf")
        self.assertTrue(status["wgcf"]["healthy"])
        self.assertEqual(status["masque"]["state"], "off")
        self.backend.start.assert_called_once()
        self.masque.start.assert_not_called()
        self.backend.guard.assert_called_with(SOURCE)
        self.assertEqual(self.ctrl.request("POST", "/disconnect", {})[1]["wgcf"]["state"], "off")
        self.backend.guard.assert_called_with(None)

    def test_failed_probe_keeps_forwarding_closed_without_details(self):
        self.backend.check.side_effect = RuntimeError("private account details")
        self.masque.check.side_effect = gw.Failure("Нет ответа")
        self.ctrl.request("POST", "/connect", REQUEST)
        status = self.wait("masque", "error")
        self.assertEqual(status["active"], "direct")
        self.assertFalse(status["wgcf"]["healthy"])
        self.assertTrue(status["wgcf"]["error"])
        self.assertNotIn("private", json.dumps(status))
        self.backend.guard.assert_not_called()
        self.masque.guard.assert_not_called()

    def test_failed_active_tunnel_closes_guard_before_connecting_masque(self):
        self.backend.check.side_effect = (None, gw.Failure("Нет ответа"))
        with patch.object(gw, "CHECK_INTERVAL", 0.01):
            self.ctrl.request("POST", "/connect", REQUEST)
            status = self.wait("masque", "connected")
        self.assertEqual(status["active"], "masque")
        self.assertEqual(status["wgcf"]["state"], "error")
        calls = self.calls.mock_calls
        self.assertLess(calls.index(call.wgcf.guard(None)), calls.index(call.wgcf.stop()))
        self.assertLess(calls.index(call.wgcf.stop()), calls.index(call.masque.start(self.ctrl.cancel, 0)))
        self.assertLess(calls.index(call.masque.check(SOURCE, self.ctrl.cancel)),
                        calls.index(call.masque.guard(SOURCE)))

    def test_masque_releases_network_before_returning_to_wgcf(self):
        outcomes = iter((gw.Failure("Нет ответа"), None))
        def verify_wgcf(source, cancel):
            error = next(outcomes, None)
            if error is not None:
                raise error
        self.backend.check.side_effect = verify_wgcf
        with patch.object(gw, "CHECK_INTERVAL", 0.005), patch.object(gw, "PREFERRED_RETRY_MIN", 0.02):
            self.ctrl.request("POST", "/connect", REQUEST)
            status = self.wait("wgcf", "connected")
        self.assertEqual(status["active"], "wgcf")
        self.assertEqual(status["masque"]["state"], "off")
        calls = self.calls.mock_calls
        self.assertLess(calls.index(call.masque.guard(SOURCE)), calls.index(call.masque.guard(None)))
        self.assertLess(calls.index(call.masque.guard(None)), calls.index(call.masque.stop()))
        self.assertLess(calls.index(call.masque.stop()), calls.index(call.wgcf.start(self.ctrl.cancel, 1)))

    def test_cleanup_failure_does_not_start_the_other_tunnel(self):
        self.backend.check.side_effect = gw.Failure("Нет ответа")
        self.backend.stop.side_effect = gw.Failure("Не удалось удалить маршрут")
        self.ctrl.request("POST", "/connect", REQUEST)
        self.wait("wgcf", "error")
        self.worker.join(1)
        self.assertFalse(self.worker.is_alive())
        self.masque.start.assert_not_called()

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
        self.assertEqual(self.ctrl.status()["wgcf"]["state"], "off")
        self.masque.start.assert_not_called()

    def test_source_change_withdraws_old_permissions_and_rechecks(self):
        self.ctrl.request("POST", "/connect", REQUEST)
        self.wait("wgcf", "connected")
        self.ctrl.request("POST", "/connect", {**REQUEST, "source": "172.29.172.4"})
        self.wait("wgcf", "connected")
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
                self.assertEqual(result, {"ip": IP, "active": "direct", **{
                    mode: {"mode": mode, "healthy": False, "state": "off", "error": ""}
                    for mode in gw.TUNNELS
                }})
        self.assertEqual(self.calls.mock_calls, [])


class NetworkTests(unittest.TestCase):
    def test_offline_start(self):
        for mode in ("wgcf", "masque"):
            with patch.object(gw, "run") as run, patch.object(gw.subprocess, "Popen") as popen:
                service = gw.Backend(mode)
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
                gw.Backend(mode).guard(SOURCE)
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
                gw.Backend("wgcf").check(SOURCE, threading.Event())
            probe.assert_not_called()

    def test_route_get_fails_closed_before_trace_on_direct_wan_or_wrong_return(self):
        for forward, reverse in (("eth0", "eth0"), ("wgcf0", "wgcf0"), ("wgcf0", "eth0")):
            service = gw.Backend("wgcf")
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

    def test_route_policy_is_replaced_between_tunnels(self):
        rules = {}
        def fake(*args, **kwargs):
            if args[0:2] == ("ip", "-j"):
                return "[]"
            if "rule" not in args:
                return ""
            verb, _, priority, *selectors = args[args.index("rule") + 1:]
            if verb == "show":
                return rules.get(priority, "")
            if verb == "add":
                rules[priority] = f"{priority}:\tfrom all {' '.join(selectors[:-2])} proto 247\n"
            if verb == "del":
                self.assertEqual(selectors, ["protocol", "247"])
                del rules[priority]
            return ""

        wgcf, masque = (gw.Backend(mode) for mode in gw.TUNNELS)
        with patch.object(gw, "run", side_effect=fake) as run:
            wgcf.routes()
            wgcf.routes()
            self.assertIn("iif wgcf0", rules["220"])
            self.assertIn("oif wgcf0", rules["222"])
            wgcf.stop()
            self.assertEqual(rules, {})
            run.assert_any_call("ip", "-4", "route", "flush", "table", gw.TABLE, "proto", "247")
            masque.routes()
            self.assertIn("iif CloudflareWARP", rules["220"])
            self.assertIn("oif CloudflareWARP", rules["222"])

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
                if args == ("ip", "-j", "link", "show"):
                    return "[]"
                if args == ("ip", "-j", "-4", "route", "get", "1.1.1.1"):
                    return '[{"dev": "eth0"}]'
                return ""
            run = stack.enter_context(patch.object(gw, "run", side_effect=fake))
            service = gw.Backend("masque")
            with self.assertRaises(gw.Failure):
                service.start(threading.Event(), 0)
            service.stop()
            service = gw.Backend("masque")
            service.start(threading.Event(), 1)
            service.stop()
            cli = ("warp-cli", "--accept-tos")
            commands = [c.args for c in run.call_args_list]
            self.assertEqual(commands.count((*cli, "registration", "new")), 1)
            self.assertIn((*cli, "tunnel", "protocol", "set", "MASQUE"), commands)
            self.assertIn((*cli, "connect"), commands)
            self.assertEqual(commands.count((*cli, "disconnect")), 2)
            self.assertEqual(daemon.return_value.terminate.call_count, 2)

    def test_masque_stop_requires_the_direct_uplink(self):
        service = gw.Backend("masque")
        service.daemon = Mock(poll=Mock(return_value=1))
        with patch.object(gw, "run", side_effect=("[]", '[{"dev": "CloudflareWARP"}]')):
            with self.assertRaisesRegex(gw.Failure, "Не восстановлен основной маршрут"):
                service.stop()

    @patch.object(gw, "prepare_masque")
    def test_masque_dead_daemon_cannot_register(self, prepare):
        with patch.object(gw.subprocess, "Popen") as daemon, patch.object(gw, "run") as run:
            daemon.return_value.poll.return_value = 1
            with self.assertRaises(gw.Failure):
                gw.Backend("masque").start(threading.Event(), 0)
            prepare.assert_called_once()
            run.assert_not_called()

    def test_wgcf_bad_existing_account_is_not_overwritten(self):
        with tempfile.TemporaryDirectory() as work, patch.object(gw, "DATA", Path(work)):
            (Path(work) / "wgcf-account.toml").touch()
            with patch.object(gw, "run") as run, self.assertRaises(gw.Failure):
                gw.Backend("wgcf").start(threading.Event(), 0)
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
                    gw.Backend("wgcf").wireguard(threading.Event(), 0)
                commands = [c.args for c in run.call_args_list]
                self.assertEqual(sum(c[:2] == ("wgcf", "register") for c in commands), 1)
                self.assertEqual(sum(c[:2] == ("wgcf", "generate") for c in commands), 1)
                self.assertNotIn(private, str(commands))
                self.assertIn(("wg", "setconf", "wgcf0", "/dev/stdin"), commands)


if __name__ == "__main__":
    unittest.main()
