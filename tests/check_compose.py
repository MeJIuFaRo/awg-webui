"""Check both installation modes without touching a running installation."""
import json
import subprocess
import unittest

SERVICES = {"events", "web", "edge", "awg", "unbound", "warp"}


def stack(build):
    args = ["docker", "compose", "--env-file", "config/.env.example", "-f", "docker-compose.yaml"]
    if build:
        args += ["-f", "deploy/docker-compose.build.yaml"]
    output = subprocess.check_output(args + ["config", "--format", "json"])
    return json.loads(output)["services"]


def mounts(service):
    return {entry["source"]: entry for entry in service.get("volumes", [])}


class TopologyTest(unittest.TestCase):
    def test_six_persistent_services(self):
        for build in (False, True):
            with self.subTest(build=build):
                services = stack(build)
                self.assertEqual(set(services), SERVICES)
                for name, service in services.items():
                    self.assertEqual(service["restart"], "unless-stopped", name)
                    if name != "unbound":  # Unbound provides a probe in its image.
                        self.assertTrue(service.get("healthcheck", {}).get("test"), name)
                    self.assertEqual("build" in service, build and name != "unbound", name)
                    self.assertFalse(service.get("privileged", False), name)
                    self.assertNotIn("/var/run/docker.sock", mounts(service), name)
                    for dep in service.get("depends_on", {}).values():
                        self.assertNotEqual(dep["condition"], "service_completed_successfully")
                self.assertEqual(services["events"]["image"], services["web"]["image"])
                self.assertNotIn("WARP_MODE", services["warp"].get("environment", {}))
                self.assertTrue({"masque-account", "wgcf-state", "warp-control"} <= mounts(services["warp"]).keys())

    def test_service_boundaries(self):
        services = stack(False)
        users = lambda volume: {s for s, config in services.items() if volume in mounts(config)}
        self.assertEqual(users("traffic"), {"events"})
        self.assertEqual(users("events"), {"events"})
        self.assertEqual(users("metrics"), {"events", "awg"})
        self.assertEqual(users("agentrun"), {"web", "awg"})
        self.assertEqual(users("auth"), {"web"})
        self.assertEqual(users("auth-key"), {"web"})
        self.assertEqual(users("identity"), {"awg"})
        self.assertEqual(users("dnsdata"), {"awg"})
        self.assertEqual(users("certificates"), {"edge"})
        self.assertEqual(users("warp-control"), {"awg", "warp"})
        self.assertEqual(users("restore"), {"events", "web"})
        for name in ("metrics", "restore"):
            self.assertTrue(mounts(services["events"])[name]["read_only"])
        self.assertEqual({s for s, c in services.items() if c.get("network_mode") == "host"}, {"events"})
        self.assertEqual({s for s, c in services.items() if c.get("ports")}, {"edge"})


if __name__ == "__main__":
    unittest.main()
