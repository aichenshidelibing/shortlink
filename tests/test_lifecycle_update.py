"""Update regressions with isolated Git repositories and Docker responses only.

Reuse fixture construction from test_lifecycle without inheriting its test methods.
No test in this module talks to the host Docker daemon or to a network registry.
"""
import copy
import json
import re
import subprocess
import unittest

import test_lifecycle as base


class UpdateRegressionTests(unittest.TestCase):
    setUp = base.LifecycleTests.setUp
    source_update = base.LifecycleTests.source_update
    assert_preserved = base.LifecycleTests.assert_preserved

    def install_fake_controls(self):
        """Add per-image pull errors and OCI deployment labels to the shared fake."""
        self.service.pull_retries = 1
        self.service.pull_retry_delay = 0
        self.service.pull_timeout = 1
        self.pull_attempts = {}
        self.pull_failures = {}
        self.label_running_app(base.git(self.root, "rev-parse", "HEAD"))
        original_docker = self.service.docker
        original_compose = self.service.compose

        def docker(*args, **kwargs):
            if args and args[0] == "pull":
                reference = args[1]
                self.pull_attempts[reference] = self.pull_attempts.get(reference, 0) + 1
                failures = self.pull_failures.get(reference, 0)
                if failures:
                    if failures > 0:
                        self.pull_failures[reference] -= 1
                    self.service.calls.append(("docker", *args))
                    if kwargs.get("check", True):
                        raise base.LifecycleError("registry request timed out: " + reference)
                    return subprocess.CompletedProcess(args, 1, "", "registry request timed out")
            return original_docker(*args, **kwargs)

        def compose(*args, **kwargs):
            result = original_compose(*args, **kwargs)
            if args and args[0] == "up":
                self.label_running_app(base.git(self.root, "rev-parse", "HEAD"))
            return result

        self.service.docker = docker
        self.service.compose = compose

    def label_running_app(self, revision, version="1.5"):
        for container in self.service.containers:
            labels = container["Config"]["Labels"]
            if labels.get("com.docker.compose.service") == "app":
                labels["org.opencontainers.image.revision"] = revision
                labels["org.opencontainers.image.version"] = version

    def output_text(self):
        # base fixture redirects stdout and retains the StringIO on the context manager.
        return self.output._new_target.getvalue()

    def action_calls(self, action):
        return [call for call in self.service.calls if call[:2] == ("compose", action)]

    def assert_no_service_changes(self):
        self.assertEqual([], self.action_calls("build"))
        self.assertEqual([], self.action_calls("up"))
        self.assertFalse((self.root / ".shortlink-backups").exists())
        self.assert_preserved()

    def assert_no_implicit_registry_pull(self):
        builds = self.action_calls("build")
        self.assertTrue(builds, "This scenario must actually rebuild the application")
        for command in builds:
            self.assertNotIn("--pull", command)
            self.assertNotIn("--pull=always", command)
        up = self.action_calls("up")
        self.assertTrue(up)
        for command in up:
            never = "--pull=never" in command or any(
                command[index:index + 2] == ("--pull", "never")
                for index in range(len(command) - 1)
            )
            self.assertTrue(never, "Service startup must not silently retry registry pulls")

    def test_same_commit_same_release_reports_no_source_update(self):
        self.install_fake_controls()
        revision = base.git(self.root, "rev-parse", "HEAD")
        self.service.update()
        output = self.output_text()
        self.assertIn("已是最新", output)
        self.assertNotIn("发现新版本", output)
        self.assertNotRegex(output, re.escape(revision[:12]) + r"\s*->\s*" + re.escape(revision[:12]))
        self.assert_no_service_changes()

    def test_same_release_new_commit_is_described_as_code_revision(self):
        self.install_fake_controls()
        self.source_update()  # fixture intentionally keeps VERSION at 1.5
        self.service.update(check_only=True)
        self.assertRegex(self.output_text(), r"同版本|相同版本|版本未变化|版本号相同")
        self.assertNotIn("发现新版本", self.output_text())
        self.assert_no_service_changes()

    def test_git_pull_does_not_hide_stale_running_container(self):
        self.install_fake_controls()
        old_revision = base.git(self.root, "rev-parse", "HEAD")
        target = self.source_update()
        base.git(self.root, "fetch", "origin", "main")
        base.git(self.root, "merge", "--ff-only", "origin/main")
        self.assertEqual(target, base.git(self.root, "rev-parse", "HEAD"))
        self.label_running_app(old_revision)
        self.service.update()
        self.assertTrue(self.action_calls("build"))
        self.assertTrue(self.action_calls("up"))
        self.assertTrue(self.service.ready_checked)
        self.assertEqual(target, self.service.state()["revision"])
        self.assert_preserved()

    def test_running_oci_revision_wins_over_stale_state_revision(self):
        self.install_fake_controls()
        revision = base.git(self.root, "rev-parse", "HEAD")
        state = self.service.state()
        state["revision"] = "0" * 40
        self.service.state_file.write_text(json.dumps(state))
        self.label_running_app(revision)
        self.service.update()
        self.assert_no_service_changes()
        self.assertNotIn("发现新版本", self.output_text())

    def test_historical_managed_image_is_not_deployed_revision_evidence(self):
        self.install_fake_controls()
        app = next(container for container in self.service.containers
                   if container["Config"]["Labels"]["com.docker.compose.service"] == "app")
        labels = app["Config"]["Labels"]
        labels.pop("org.opencontainers.image.revision", None)
        labels.pop("org.opencontainers.image.version", None)
        state = self.service.state()
        state.pop("app_image_ids", None)
        state["revision"] = "b" * 40
        state["managed_image_ids"] = [app["Image"], "sha256:" + "c" * 64]
        revision, _ = self.service.deployed_app("app", app, state)
        self.assertFalse(revision, "Cleanup history cannot prove which commit a running image contains")

    def test_healthy_old_app_after_up_is_not_recorded_as_deployed(self):
        self.install_fake_controls()
        original_revision = self.service.state()["revision"]
        old_containers = copy.deepcopy(self.service.containers)
        target = self.source_update()
        original_compose = self.service.compose

        def compose(*args, **kwargs):
            result = original_compose(*args, **kwargs)
            if args and args[0] == "up":
                self.service.containers = copy.deepcopy(old_containers)
            return result

        self.service.compose = compose
        with self.assertRaises(base.LifecycleError):
            self.service.update()
        self.assertNotEqual(original_revision, target)
        self.assertTrue(self.action_calls("build"))
        self.assertTrue(self.action_calls("up"))
        self.assertTrue(self.service.ready_checked)
        self.assertEqual(original_revision, self.service.state()["revision"])
        self.assert_preserved()

    def test_healthy_old_runtime_image_after_up_is_not_recorded_as_deployed(self):
        self.install_fake_controls()
        original_revision = self.service.state()["revision"]
        old_mysql = copy.deepcopy(next(container for container in self.service.containers
                                      if container["Config"]["Labels"]["com.docker.compose.service"] == "mysql"))
        old_mysql_id = old_mysql["Image"]
        target = self.source_update()
        self.service.registry["mysql:8.4"] = "sha256:" + "9" * 64
        original_compose = self.service.compose

        def compose(*args, **kwargs):
            result = original_compose(*args, **kwargs)
            if args and args[0] == "up":
                self.service.containers = [copy.deepcopy(old_mysql)
                                           if container["Config"]["Labels"]["com.docker.compose.service"] == "mysql"
                                           else container for container in self.service.containers]
            return result

        self.service.compose = compose
        with self.assertRaises(base.LifecycleError):
            self.service.update()
        self.assertNotEqual(original_revision, target)
        self.assertTrue(self.action_calls("build"))
        self.assertTrue(self.action_calls("up"))
        self.assertTrue(self.service.ready_checked)
        state = self.service.state()
        self.assertEqual(original_revision, state["revision"])
        self.assertEqual(old_mysql_id, state["images"]["mysql:8.4"])
        self.assert_preserved()

    def test_runtime_only_upgrade_rejects_unexpected_healthy_app_image(self):
        self.install_fake_controls()
        original_state = self.service.state()
        self.service.registry["mysql:8.4"] = "sha256:" + "9" * 64
        original_compose = self.service.compose

        def compose(*args, **kwargs):
            result = original_compose(*args, **kwargs)
            if args and args[0] == "up":
                app = next(container for container in self.service.containers
                           if container["Config"]["Labels"]["com.docker.compose.service"] == "app")
                app["Image"] = "sha256:" + "c" * 64
            return result

        self.service.compose = compose
        with self.assertRaises(base.LifecycleError):
            self.service.update()
        self.assertEqual([], self.action_calls("build"))
        self.assertTrue(self.action_calls("up"))
        self.assertTrue(self.service.ready_checked)
        state = self.service.state()
        self.assertEqual(original_state["revision"], state["revision"])
        self.assertEqual(original_state["app_image_ids"], state["app_image_ids"])
        self.assertEqual(original_state["images"], state["images"])
        self.assert_preserved()

    def test_base_rebuild_rejects_old_app_image_with_matching_commit(self):
        self.install_fake_controls()
        original_state = self.service.state()
        old_app_id = original_state["app_image_ids"]["app"]
        self.service.registry["alpine:test"] = "sha256:" + "9" * 64
        original_compose = self.service.compose

        def compose(*args, **kwargs):
            result = original_compose(*args, **kwargs)
            if args and args[0] == "up":
                app = next(container for container in self.service.containers
                           if container["Config"]["Labels"]["com.docker.compose.service"] == "app")
                app["Image"] = old_app_id
                self.assertEqual(original_state["revision"],
                                 app["Config"]["Labels"]["org.opencontainers.image.revision"])
            return result

        self.service.compose = compose
        with self.assertRaises(base.LifecycleError):
            self.service.update()
        self.assertTrue(self.action_calls("build"))
        self.assertTrue(self.action_calls("up"))
        self.assertTrue(self.service.ready_checked)
        state = self.service.state()
        self.assertEqual(original_state["revision"], state["revision"])
        self.assertEqual(original_state["app_image_ids"], state["app_image_ids"])
        self.assertEqual(original_state["build_bases"], state["build_bases"])
        self.assert_preserved()

    def test_missing_state_is_not_announced_as_a_new_release(self):
        self.install_fake_controls()
        self.service.state_file.unlink()
        self.service.update(check_only=True)
        output = self.output_text()
        self.assertNotIn("发现新版本", output)
        self.assertRegex(output, r"核验|校验|初始化|基线|未知|无法确认|未确认")
        self.assert_no_service_changes()

    def test_first_base_image_cache_is_not_an_application_update(self):
        self.install_fake_controls()
        old_id = self.service.images.pop("alpine:test")
        self.assertEqual(old_id, self.service.registry["alpine:test"])
        self.service.update()
        self.assertRegex(self.output_text(), r"首次|补齐.*缓存|建立.*缓存")
        self.assertNotIn("发现新版本", self.output_text())
        self.assert_no_service_changes()

    def test_transient_pull_failure_retries_until_success(self):
        self.install_fake_controls()
        reference = "tiago2/cap:latest"
        self.service.pull_retries = 3
        self.pull_failures[reference] = 2
        result = self.service.pull_image(reference)
        self.assertEqual(3, self.pull_attempts[reference])
        self.assertTrue(result["verified"])
        self.assertEqual(self.service.registry[reference], result["id"])

    def test_repeated_pull_failure_with_cache_returns_unverified_cache(self):
        self.install_fake_controls()
        reference = "tiago2/cap:latest"
        self.service.pull_retries = 3
        self.pull_failures[reference] = -1
        before = self.service.images[reference]
        result = self.service.pull_image(reference)
        self.assertEqual(3, self.pull_attempts[reference])
        self.assertEqual(before, result["id"])
        self.assertEqual(before, result["before"])
        self.assertFalse(result["verified"])

    def test_cached_failure_continues_all_checks_and_applies_code_update(self):
        self.install_fake_controls()
        target = self.source_update()
        self.pull_failures["tiago2/cap:latest"] = -1
        self.service.update()
        self.assertEqual(set(self.service.registry), set(self.pull_attempts))
        self.assertIn("valkey/valkey:9-alpine", self.pull_attempts)
        self.assertEqual(target, base.git(self.root, "rev-parse", "HEAD"))
        self.assert_no_implicit_registry_pull()
        self.assertRegex(self.output_text(), r"缓存")
        self.assertRegex(self.output_text(), r"未确认|无法确认|未验证|未能确认")
        self.assertNotIn("全部配置镜像均为最新", self.output_text())
        self.assertTrue(self.service.ready_checked)
        self.assert_preserved()

    def test_cached_failure_without_actual_changes_does_not_restart_services(self):
        self.install_fake_controls()
        self.pull_failures["tiago2/cap:latest"] = -1
        self.service.update()
        self.assertEqual(set(self.service.registry), set(self.pull_attempts))
        self.assert_no_service_changes()
        self.assertRegex(self.output_text(), r"缓存")
        self.assertRegex(self.output_text(), r"未确认|无法确认|未验证|未能确认")
        self.assertNotIn("全部配置镜像均为最新", self.output_text())

    def test_missing_uncached_images_are_summarized_after_all_checks(self):
        self.install_fake_controls()
        original_revision = base.git(self.root, "rev-parse", "HEAD")
        self.source_update()
        missing = {"tiago2/cap:latest", "mysql:8.4"}
        for reference in missing:
            self.service.images.pop(reference)
            self.pull_failures[reference] = -1
        self.service.containers = [container for container in self.service.containers
                                   if container["Config"]["Labels"]["com.docker.compose.service"] not in {"cap", "mysql"}]
        with self.assertRaises(base.LifecycleError) as caught:
            self.service.update()
        self.assertEqual(set(self.service.registry), set(self.pull_attempts))
        for reference in missing:
            self.assertIn(reference, str(caught.exception))
        self.assertEqual(original_revision, base.git(self.root, "rev-parse", "HEAD"))
        self.assert_no_service_changes()
        self.assertEqual(original_revision, self.service.state()["revision"])

    def test_check_only_preserves_deployed_revision_and_records_downloaded_image(self):
        self.install_fake_controls()
        original_revision = base.git(self.root, "rev-parse", "HEAD")
        self.source_update()
        self.service.registry["alpine:test"] = "sha256:" + "9" * 64
        self.pull_failures["tiago2/cap:latest"] = -1
        self.service.update(check_only=True)
        state = self.service.state()
        self.assertEqual(original_revision, state["revision"])
        self.assertIn(self.service.registry["alpine:test"], state["managed_image_ids"])
        self.assertEqual(original_revision, base.git(self.root, "rev-parse", "HEAD"))
        self.assert_no_service_changes()
        self.assertNotIn("全部配置镜像均为最新", self.output_text())

    def test_downloads_are_tracked_even_when_a_different_image_has_no_cache(self):
        self.install_fake_controls()
        original_revision = base.git(self.root, "rev-parse", "HEAD")
        self.service.registry["alpine:test"] = "sha256:" + "9" * 64
        self.service.images.pop("tiago2/cap:latest")
        self.service.containers = [container for container in self.service.containers
                                   if container["Config"]["Labels"]["com.docker.compose.service"] != "cap"]
        self.pull_failures["tiago2/cap:latest"] = -1
        with self.assertRaises(base.LifecycleError):
            self.service.update()
        self.assertIn(self.service.registry["alpine:test"], self.service.state()["managed_image_ids"])
        self.assertEqual(original_revision, self.service.state()["revision"])
        self.assert_no_service_changes()


if __name__ == "__main__":
    unittest.main()
