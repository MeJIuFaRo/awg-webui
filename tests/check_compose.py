"""Check both installation modes without touching a running installation."""
import json
import os
from pathlib import Path
import re
import subprocess
import unittest

SERVICES = {"events", "web", "awg", "unbound", "warp", "updater"}


def config(build, **overrides):
    args = ["docker", "compose", "--env-file", "config/.env.example", "-f", "docker-compose.yaml"]
    if build:
        args += ["-f", "deploy/docker-compose.build.yaml"]
    env = os.environ.copy()
    for key in re.findall(r"\$\{(\w+):-", Path("docker-compose.yaml").read_text()):
        env.pop(key, None)
    env.update(overrides)
    output = subprocess.check_output(args + ["config", "--format", "json"], env=env)
    return json.loads(output)


def stack(build, **overrides):
    return config(build, **overrides)["services"]


class TopologyTest(unittest.TestCase):
    def test_short_template_keeps_advanced_defaults(self):
        lines = Path("config/.env.example").read_text(encoding="utf-8").splitlines()
        self.assertEqual([line for line in lines if line and not line.startswith("#")], [
            "SERVER_HOST=", "WEB_LAN_IPS=auto", "AWG_PORT=", "WEB_USERNAME=admin",
            "WEB_PASSWORD=", "TZ=Europe/Moscow", "lang=EN",
        ])
        services = stack(False)
        agent = services["awg"]["environment"]
        self.assertEqual(agent["AWG_PORT"], "")
        self.assertEqual(agent["AWG_JC"], "")
        self.assertEqual(agent["AWG_SUBNET"], "10.8.1.0/24")
        self.assertEqual(agent["AWG_DNS"], "172.29.172.254")
        self.assertEqual(agent["DNS_UPDATE_TIME"], "04:30")
        self.assertEqual(agent["DNS_FILTER_ENABLED"], "false")
        self.assertEqual(services["web"]["environment"]["WEB_PASSWORD"], "")

    def test_explicit_settings_stay_scoped_to_their_services(self):
        services = stack(False, AWG_PORT="47000", AWG_DNS="172.29.172.201", AWG_MTU="1400",
                         DNS_FILTER_ENABLED="true", EVENTS_PORT="5514", WEB_PASSWORD="example-only")
        for name, service in services.items():
            env = service.get("environment", {})
            self.assertEqual(env.get("AWG_PORT"), "47000" if name in {"awg", "events"} else None)
            self.assertEqual(env.get("WEB_PASSWORD"), "example-only" if name == "web" else None)
            self.assertEqual(env.get("AWG_MTU"), "1400" if name == "awg" else None)
            self.assertEqual(env.get("DNS_FILTER_ENABLED"), "true" if name == "awg" else None)
            self.assertEqual(service["logging"]["options"]["syslog-address"], "udp://127.0.0.1:5514")
            self.assertEqual(service["logging"]["options"]["tag"], "awg-ui-" + name)
        self.assertEqual(services["unbound"]["networks"]["vpn"]["ipv4_address"], "172.29.172.201")
        self.assertEqual(services["awg"]["environment"]["AWG_DNS"], "172.29.172.201")

    def test_journal_container_names(self):
        for overrides, project in [({}, "awg-webui"), ({"COMPOSE_PROJECT_NAME": "test-panel"}, "test-panel")]:
            with self.subTest(project=project):
                services = stack(False, **overrides)
                self.assertEqual(services["web"]["environment"]["AWG_COMPOSE_PROJECT"], project)
                self.assertEqual(services["awg"]["container_name"], "amnezia-awg2")
                self.assertEqual(services["unbound"]["container_name"], "amnezia-dns")
                for name in ("web", "events", "warp", "updater"):
                    self.assertNotIn("container_name", services[name])

    def test_panel_language(self):
        for overrides, expected in [({}, "EN"), ({"lang": ""}, "EN"), ({"lang": "RU"}, "RU")]:
            with self.subTest(overrides=overrides):
                services = stack(False, **overrides)
                self.assertEqual(services["web"]["environment"]["AWG_UI_LANG"], expected)
                self.assertNotIn("AWG_UI_LANG", services["events"].get("environment", {}))

    def test_six_persistent_services(self):
        for build in (False, True):
            with self.subTest(build=build):
                services = stack(build)
                self.assertEqual(set(services), SERVICES)
                for name, service in services.items():
                    self.assertEqual(service["restart"], "unless-stopped", name)
                    if name != "unbound":  # Unbound provides a probe in its image.
                        self.assertTrue(service.get("healthcheck", {}).get("test"), name)
                    self.assertEqual("build" in service, build, name)
                    self.assertFalse(service.get("privileged", False), name)
                    for mount in service.get("volumes", []):
                        if mount["source"].endswith("/docker.sock"):
                            self.assertEqual(name, "updater")
                    for dep in service.get("depends_on", {}).values():
                        self.assertNotEqual(dep["condition"], "service_completed_successfully")
                self.assertEqual(services["events"]["image"], services["web"]["image"])
                self.assertEqual(len({s["image"] for s in services.values()}), 5)
                resolver = services["unbound"]
                self.assertIsNone(resolver.get("command"))
                self.assertIsNone(resolver.get("entrypoint"))
                if build:
                    self.assertEqual(resolver["build"]["dockerfile"], "deploy/Dockerfile.unbound")
                else:
                    self.assertEqual(resolver["image"], "mejiufaro/awg-webui-unbound:latest")
                self.assertNotIn("WARP_MODE", services["warp"].get("environment", {}))

    def test_five_volumes_and_writers(self):
        # Index by destination. Readers can use multiple different subpaths of a volume.
        writers = {
            "awg": ("awg_data", "/vol/awg_data"),
            "web": ("web_data", "/vol/web_data"),
            "events": ("events_data", "/vol/events_data"),
            "warp": ("warp_data", "/vol/warp_data"),
            "updater": ("updater_data", "/run/awg-webui-update"),
        }
        logging = ("/run/awg-logging", "events_data", "logging")
        readers = {
            "events": [("/run/metrics", "awg_data", "metrics"),
                       ("/vol/web_data/restore", "web_data", "restore")],
            "awg": [logging, ("/run/awg-port", "events_data", "port-run"),
                    ("/run/warp", "warp_data", "warp-control")],
            "web": [("/vol/awg_control/" + k, "awg_data", k) for k in ("agentrun", "dnsrun", "proxy")]
                   + [("/vol/events_data/" + k, "events_data", k)
                      for k in ("eventrun", "panel_addresses", "logging")]
                   + [("/run/awg-webui-update", "updater_data", "")],
            "updater": [logging], "unbound": [logging], "warp": [logging],
        }
        for build in (False, True):
            spec = config(build)
            self.assertEqual(set(spec["volumes"]), {key for key, _ in writers.values()})
            for name, service in spec["services"].items():
                volumes = [m for m in service.get("volumes", []) if m["type"] == "volume"]
                expected = [(path, source, key, True, bool(key)) for path, source, key in readers[name]]
                if name in writers:
                    source, target = writers[name]
                    expected.append((target, source, "", False, False))
                actual = []
                for m in volumes:
                    opts = m.get("volume") or {}
                    actual.append((m["target"], m["source"], opts.get("subpath", ""),
                                   m.get("read_only", False), opts.get("nocopy", False)))
                self.assertCountEqual(actual, expected, name)

    def test_service_boundaries(self):
        services = stack(False)
        resolver = Path("deploy/unbound.sh").read_text(encoding="utf-8")
        self.assertIn("control-interface: /opt/unbound/etc/unbound/var/awg-log.sock", resolver)
        self.assertIn("exec /opt/unbound/sbin/unbound", resolver)
        self.assertIn("FROM mvance/unbound:1.22.0", Path("deploy/Dockerfile.unbound").read_text())
        updater = services["updater"]
        self.assertTrue(updater["read_only"])
        self.assertEqual(updater["network_mode"], "none")
        self.assertEqual(updater["cap_drop"], ["ALL"])
        self.assertEqual(updater["user"], "0:10001")
        self.assertEqual(updater["image"], "mejiufaro/awg-webui-updater:latest")
        self.assertEqual(set(updater["environment"]), {"AWG_COMPOSE_PROJECT"})
        binds = {m["target"]: m for m in updater["volumes"] if m["type"] == "bind"}
        self.assertEqual(set(binds), {"/var/run/docker.sock", "/project/docker-compose.yaml"})
        self.assertEqual(binds["/var/run/docker.sock"]["source"], "/var/run/docker.sock")
        self.assertTrue(binds["/project/docker-compose.yaml"]["read_only"])
        self.assertEqual({s for s, c in services.items() if c.get("network_mode") == "host"}, {"events"})
        self.assertEqual({s for s, c in services.items() if c.get("ports")}, {"web"})
        self.assertEqual({(p["target"], str(p["published"]), p["protocol"]) for p in services["web"]["ports"]},
                         {(80, "80", "tcp"), (443, "443", "tcp")})
        self.assertEqual(set(services["web"]["networks"]), {"admin"})


if __name__ == "__main__":
    unittest.main()
