"""Uninstall regressions; real temporary Git repositories, simulated Docker only."""
import json
import unittest

import test_lifecycle as base


class UninstallDocker(base.SimulatedDocker):
    """Extend the shared fake to fail individual removals and expose resource labels."""

    def __init__(self, root):
        super().__init__(root)
        self.blocked_volumes = set()
        self.blocked_networks = set()

    def docker(self, *args, **kwargs):
        if args[:2] in [("volume", "inspect"), ("network", "inspect")]:
            self.calls.append(("docker", *args))
            names = [name for name in args[2:] if not name.startswith("-")]
            payload = [{"Name": name, "Labels": {"com.docker.compose.project": "shortlink"}} for name in names]
            return base.subprocess.CompletedProcess(args, 0, json.dumps(payload), "")
        if args[:2] == ("volume", "rm") and args[2] in self.blocked_volumes:
            self.calls.append(("docker", *args))
            raise base.LifecycleError("volume busy: " + args[2])
        if args[:2] == ("network", "rm") and args[2] in self.blocked_networks:
            self.calls.append(("docker", *args))
            raise base.LifecycleError("network busy: " + args[2])
        return super().docker(*args, **kwargs)


class UninstallRegressionTests(unittest.TestCase):
    def setUp(self):
        # Reuse fixture setup, without inheriting and rerunning its unrelated tests.
        self.fixture = base.LifecycleTests(methodName="runTest")
        self.fixture.setUp()
        self.addCleanup(self.fixture.doCleanups)
        self.root = self.fixture.root
        self.service = UninstallDocker(self.root)
        self.service.record()
        self.service.calls.clear()

    def removals(self, resource):
        return [call for call in self.service.calls if call[:3] == ("docker", resource, "rm")]

    def assert_no_removals(self):
        for resource in ["container", "volume", "network", "image"]:
            self.assertFalse(self.removals(resource), self.service.calls)

    def test_cleanup_continues_after_individual_errors_and_reports_all_failures(self):
        blocked_volume = self.service.volumes[0]
        blocked_network = self.service.networks[0]
        self.service.blocked_volumes.add(blocked_volume)
        self.service.blocked_networks.add(blocked_network)
        with self.assertRaises(base.LifecycleError) as caught:
            self.service.uninstall(yes=True)

        self.assertEqual([], self.service.containers)
        self.assertEqual([blocked_volume], self.service.volumes)
        self.assertEqual([blocked_network], self.service.networks)
        self.assertTrue(self.removals("image"), "Image cleanup must still run after volume/network errors")
        message = str(caught.exception)
        self.assertIn(blocked_volume, message)
        self.assertIn(blocked_network, message)
        self.assertTrue((self.root / "go.mod").exists())
        self.assertTrue((self.root / ".shortlink-state.json").exists())
        self.fixture.assert_preserved()

    def test_failed_cleanup_can_be_retried_with_configuration_intact(self):
        self.service.blocked_volumes.add(self.service.volumes[0])
        with self.assertRaises(base.LifecycleError):
            self.service.uninstall(yes=True)
        self.service.blocked_volumes.clear()
        self.service.uninstall(yes=True)
        self.assertFalse(self.root.exists())
        self.assertEqual([], self.service.volumes)
        self.assertEqual([], self.service.networks)

    def test_corrupt_state_does_not_block_label_verified_uninstall(self):
        self.service.state_file.write_text("{invalid-json")
        self.service.uninstall(yes=True)
        self.assertFalse(self.root.exists())
        self.assertEqual([], self.service.containers)
        self.assertEqual([], self.service.volumes)
        self.assertEqual([], self.service.networks)

    def test_state_from_other_installation_is_still_rejected_before_removal(self):
        state = self.service.state()
        state["root"] = "/other/installation"
        self.service.state_file.write_text(json.dumps(state))
        with self.assertRaises(base.LifecycleError):
            self.service.uninstall(yes=True, keep_source=True)
        self.assert_no_removals()
        self.fixture.assert_preserved()

    def test_explicit_external_volume_survives_even_with_matching_project_label(self):
        external = self.service.volumes[0]
        self.service.config["volumes"] = {
            "mysql-data": {"name": external, "external": True},
            "redis-data": {"name": self.service.volumes[1]},
            "cap-valkey-data": {"name": self.service.volumes[2]},
        }
        self.service.uninstall(yes=True, keep_source=True)
        self.assertEqual([external], self.service.volumes)
        self.assertFalse(any(external in call[3:] for call in self.removals("volume")))
        self.assertTrue((self.root / "go.mod").exists())
        self.assertFalse((self.root / ".env").exists())

    def test_unrelated_image_alias_is_retained(self):
        mysql_image = self.service.images["mysql:8.4"]
        alias = "unrelated/manual:keep"
        self.service.images[alias] = mysql_image
        self.service.uninstall(yes=True, keep_source=True)
        self.assertEqual(mysql_image, self.service.images.get(alias))
        self.assertFalse(any(alias in call[3:] for call in self.removals("image")))

    def test_image_inspect_daemon_error_is_reported_and_keeps_recovery_files(self):
        failed_image = self.service.images["mysql:8.4"]
        original_docker = self.service.docker

        def inspect_error(*args, **kwargs):
            if args[:2] == ("image", "inspect") and args[-1] == failed_image:
                self.service.calls.append(("docker", *args))
                error = "Error response from daemon: internal server error"
                if kwargs.get("check", True):
                    raise base.LifecycleError(error + ": " + failed_image)
                return base.subprocess.CompletedProcess(args, 1, "", error)
            return original_docker(*args, **kwargs)

        self.service.docker = inspect_error
        with self.assertRaises(base.LifecycleError) as caught:
            self.service.uninstall(yes=True)

        self.assertIn(failed_image, str(caught.exception))
        self.assertEqual([], self.service.containers)
        self.assertEqual([], self.service.volumes)
        self.assertEqual([], self.service.networks)
        self.assertTrue(self.removals("image"), "Other image cleanup must continue after an inspect error")
        self.assertEqual(failed_image, self.service.images.get("mysql:8.4"))
        self.assertTrue((self.root / "go.mod").exists())
        self.assertTrue((self.root / ".shortlink-state.json").exists())
        self.fixture.assert_preserved()

    def test_backup_inventory_cannot_turn_source_directory_into_cleanup_target(self):
        marker = self.root / "web/source.html"
        marker.parent.mkdir()
        marker.write_text("source must survive --keep-source")
        state = self.service.state()
        state["backup_dirs"] = [str(marker.parent)]
        self.service.state_file.write_text(json.dumps(state))
        try:
            self.service.uninstall(yes=True, keep_source=True)
        except base.LifecycleError:
            # Rejecting invalid inventory before cleanup is also safe.
            pass
        self.assertTrue(marker.exists())
        self.assertEqual("source must survive --keep-source", marker.read_text())


if __name__ == "__main__":
    unittest.main()
