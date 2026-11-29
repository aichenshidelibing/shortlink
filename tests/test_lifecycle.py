"""Lifecycle regression tests: isolated Git remotes and simulated Docker, never the host daemon."""
import contextlib
import gzip
import importlib.util
import io
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

SOURCE_ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location("shortlink_lifecycle", SOURCE_ROOT / "scripts/lifecycle.py")
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
Lifecycle, LifecycleError = module.Lifecycle, module.LifecycleError


def git(root, *args):
    return subprocess.run(["git", "-C", str(root), *args], text=True, check=True,
                          stdout=subprocess.PIPE, stderr=subprocess.PIPE).stdout.strip()


class SimulatedDocker(Lifecycle):
    def __init__(self, root):
        super().__init__(root)
        self.calls = []
        self.config = {"name": "shortlink", "services": {
            "app": {"build": {"context": str(root)}, "ports": [{"published": "8080", "host_ip": "127.0.0.1"}]},
            "mysql": {"image": "mysql:8.4"}, "redis": {"image": "redis:8-alpine"},
            "cap": {"image": "tiago2/cap:latest"}, "cap-valkey": {"image": "valkey/valkey:9-alpine"},
        }}
        refs = ["mysql:8.4", "redis:8-alpine", "tiago2/cap:latest", "valkey/valkey:9-alpine", "golang:test", "alpine:test"]
        self.images = {ref: "sha256:" + str(i) * 64 for i, ref in enumerate(refs, 1)}
        self.registry = dict(self.images)
        self.images["shortlink-app:latest"] = "sha256:" + "a" * 64
        self.containers = [self.container(name, item.get("image")) for name, item in self.config["services"].items()]
        self.volumes = ["shortlink_mysql-data", "shortlink_redis-data", "shortlink_cap-valkey-data"]
        self.networks = ["shortlink_shortlink"]
        self.shared = set()
        self.fail_pull = self.fail_build = self.fail_volume = False
        self.ready_checked = False
        self.build_labels = {}

    def container(self, name, ref=None):
        return {"Id": name + "-container", "Image": self.images.get(ref, "sha256:" + "a" * 64),
                "Config": {"Image": ref or "shortlink-app:latest", "Labels": {"com.docker.compose.project": "shortlink", "com.docker.compose.service": name,
                                      "com.docker.compose.project.working_dir": str(self.root)}},
                "State": {"Running": True, "Health": {"Status": "healthy"}},
                "Mounts": [{"Type": "volume", "Name": "external-user-volume"}]}

    def docker(self, *args, **kwargs):
        self.calls.append(("docker", *args))
        output = ""
        if args[0] == "info":
            output = "27.0"
        elif args[:2] == ("ps", "-a"):
            if "--format" in args:
                output = "shortlink\n" if self.containers else ""
            elif any(str(a).startswith("ancestor=") for a in args):
                image = next(a.split("=", 1)[1] for a in args if a.startswith("ancestor="))
                output = "other-project-container" if image in self.shared else ""
            else:
                output = "\n".join(c["Id"] for c in self.containers)
        elif args[:2] == ("container", "inspect"):
            output = json.dumps(self.containers)
        elif args[:2] == ("container", "rm"):
            self.containers = [c for c in self.containers if c["Id"] not in args[2:]]
        elif args[:2] in [("volume", "inspect"), ("network", "inspect")]:
            output = json.dumps([{"Name": args[2], "Labels": {"com.docker.compose.project": "shortlink"}}])
        elif args[:2] == ("volume", "ls"):
            output = "\n".join(self.volumes)
        elif args[:2] == ("network", "ls"):
            output = "\n".join(self.networks)
        elif args[:2] == ("volume", "rm"):
            if self.fail_volume:
                raise LifecycleError("volume busy")
            self.volumes.remove(args[2])
        elif args[:2] == ("network", "rm"):
            self.networks.remove(args[2])
        elif args[:2] == ("image", "ls"):
            output = ""
        elif args[:2] == ("image", "inspect"):
            ref = args[-1]
            image = self.images.get(ref, ref if ref in self.images.values() else "")
            if not image:
                return subprocess.CompletedProcess(args, 1, "", "Error response from daemon: No such image: " + ref)
            output = image if "--format" in args else json.dumps([{"Id": image, "RepoTags": [r for r, i in self.images.items() if i == image]}])
        elif args[:2] == ("image", "rm"):
            ref = args[2]
            if ref.startswith("sha256:"):
                self.images = {r: image for r, image in self.images.items() if image != ref}
            else:
                self.images.pop(ref, None)
        elif args[0] == "pull":
            if self.fail_pull:
                raise LifecycleError("registry unavailable")
            self.images[args[1]] = self.registry[args[1]]
        else:
            raise AssertionError(args)
        return subprocess.CompletedProcess(args, 0, output, "")

    def compose(self, *args, **kwargs):
        self.calls.append(("compose", *args))
        if args == ("config", "--format", "json"):
            output = json.dumps(self.config)
        elif args == ("config", "--quiet"):
            output = ""
        elif args[0] == "build":
            if self.fail_build:
                raise LifecycleError("build failed")
            self.images["shortlink-app:latest"] = "sha256:" + "b" * 64
            arguments = {argument.split("=", 1)[0]: argument.split("=", 1)[1]
                         for argument in args if "=" in argument}
            self.build_labels = {"org.opencontainers.image.revision": arguments.get("VCS_REF", ""),
                                 "org.opencontainers.image.version": arguments.get("APP_VERSION", "")}
            output = ""
        elif args[0] == "up":
            self.containers = [self.container(name, item.get("image")) for name, item in self.config["services"].items()]
            self.containers[0]["Image"] = self.images.get("shortlink-app:latest", self.containers[0]["Image"])
            self.containers[0]["Config"]["Labels"].update(self.build_labels)
            output = ""
        else:
            raise AssertionError(args)
        return subprocess.CompletedProcess(args, 0, output, "")

    def wait_ready(self, config, timeout=180):
        self.ready_checked = True


class LifecycleTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="shortlink-lifecycle-test-")
        self.addCleanup(self.temp.cleanup)
        self.area = Path(self.temp.name)
        self.seed = self.area / "seed"
        self.seed.mkdir()
        git(self.seed, "init", "-b", "main")
        git(self.seed, "config", "user.name", "Lifecycle Test")
        git(self.seed, "config", "user.email", "lifecycle-test@example.invalid")
        initial = {"VERSION": "1.5\n", "go.mod": "module shortlink\n", "Dockerfile": "FROM golang:test AS build\nFROM alpine:test\n",
                   "docker-compose.yml": "services: {}\n", "deploy.sh": "#!/bin/bash\n", ".gitignore": ".env\nconfigs/config.yaml\n.shortlink-*\n"}
        for name, value in initial.items():
            (self.seed / name).write_text(value)
        git(self.seed, "add", ".")
        git(self.seed, "commit", "-m", "initial")
        self.remote = self.area / "remote.git"
        subprocess.run(["git", "clone", "--bare", str(self.seed), str(self.remote)], check=True, capture_output=True)
        git(self.seed, "remote", "add", "origin", str(self.remote))
        self.root = self.area / "shortlink"
        subprocess.run(["git", "clone", str(self.remote), str(self.root)], check=True, capture_output=True)
        (self.root / ".env").write_text('ADMIN_PASSWORD="keep-$(touch NEVER)-me"\nENCRYPTION_KEY="same-key"\n')
        (self.root / "configs").mkdir()
        (self.root / "configs/config.yaml").write_text("original private configuration\n")
        fake_bin = self.area / "bin"
        fake_bin.mkdir()
        fake_docker = fake_bin / "docker"
        fake_docker.write_text('#!/bin/sh\n[ "$DUMP_FAIL" != "1" ] || exit 1\nprintf -- "-- isolated SQL backup\\nCREATE DATABASE test;\\n"\n')
        fake_docker.chmod(0o755)
        self.environment = patch.dict(os.environ, {"PATH": str(fake_bin) + ":" + os.environ["PATH"], "DUMP_FAIL": "0"})
        self.environment.start()
        self.addCleanup(self.environment.stop)
        self.service = SimulatedDocker(self.root)
        self.service.pull_retries = 1
        self.service.pull_retry_delay = 0
        self.service.record()
        self.service.calls.clear()
        self.original_env = (self.root / ".env").read_bytes()
        self.original_config = (self.root / "configs/config.yaml").read_bytes()
        self.output = contextlib.redirect_stdout(io.StringIO())
        self.output.__enter__()
        self.addCleanup(self.output.__exit__, None, None, None)

    def source_update(self):
        (self.seed / "change.txt").write_text("new release source")
        git(self.seed, "add", "change.txt")
        git(self.seed, "commit", "-m", "release")
        git(self.seed, "push", "origin", "main")
        return git(self.seed, "rev-parse", "HEAD")

    def assert_preserved(self):
        self.assertEqual(self.original_env, (self.root / ".env").read_bytes())
        self.assertEqual(self.original_config, (self.root / "configs/config.yaml").read_bytes())
        self.assertFalse((self.root / "NEVER").exists())
        self.assertFalse(any(call[:3] == ("compose", "down", "-v") for call in self.service.calls))

    def test_no_updates_does_not_backup_build_or_restart(self):
        self.service.update()
        self.assertEqual(6, sum(c[:2] == ("docker", "pull") for c in self.service.calls))
        self.assertFalse(any(c[:2] in [("compose", "build"), ("compose", "up")] for c in self.service.calls))
        self.assertFalse((self.root / ".shortlink-backups").exists())
        self.assert_preserved()

    def test_source_update_fast_forwards_backups_and_builds(self):
        target = self.source_update()
        self.service.update()
        self.assertEqual(target, git(self.root, "rev-parse", "HEAD"))
        self.assertTrue(any(c[:2] == ("compose", "build") for c in self.service.calls))
        backup = self.service.backup_path
        self.assertEqual(self.original_env, (backup / "env").read_bytes())
        self.assertIn("CREATE DATABASE", gzip.open(backup / "mysql.sql.gz", "rt").read())
        self.assertEqual(0o600, (backup / "env").stat().st_mode & 0o777)
        self.assertTrue(self.service.ready_checked)
        self.assert_preserved()

    def test_runtime_image_update_does_not_rebuild_app(self):
        self.service.registry["mysql:8.4"] = "sha256:" + "9" * 64
        self.service.update()
        self.assertTrue(any(c[:2] == ("compose", "up") for c in self.service.calls))
        self.assertFalse(any(c[:2] == ("compose", "build") for c in self.service.calls))
        self.assert_preserved()

    def test_base_image_update_rebuilds_app(self):
        self.service.registry["golang:test"] = "sha256:" + "9" * 64
        self.service.update()
        self.assertTrue(any(c[:2] == ("compose", "build") for c in self.service.calls))
        self.assert_preserved()

    def test_check_only_pulls_without_applying_then_real_update_applies(self):
        old = git(self.root, "rev-parse", "HEAD")
        self.source_update()
        self.service.registry["mysql:8.4"] = "sha256:" + "9" * 64
        self.service.update(check_only=True)
        self.assertEqual(old, git(self.root, "rev-parse", "HEAD"))
        self.assertFalse(any(c[:2] == ("compose", "up") for c in self.service.calls))
        self.assertFalse((self.root / ".shortlink-backups").exists())
        self.service.calls.clear()
        self.service.update()
        self.assertTrue(any(c[:2] == ("compose", "up") for c in self.service.calls))
        self.assert_preserved()

    def test_dirty_worktree_stops_before_pull(self):
        (self.root / "local-change").write_text("keep")
        with self.assertRaisesRegex(LifecycleError, "未提交"):
            self.service.update()
        self.assertFalse(any(c[:2] == ("docker", "pull") for c in self.service.calls))

    def test_diverged_git_history_is_not_overwritten(self):
        self.source_update()
        git(self.root, "config", "user.name", "Lifecycle Test")
        git(self.root, "config", "user.email", "lifecycle-test@example.invalid")
        (self.root / "local.txt").write_text("local commit")
        git(self.root, "add", "local.txt")
        git(self.root, "commit", "-m", "local divergence")
        head = git(self.root, "rev-parse", "HEAD")
        with self.assertRaisesRegex(LifecycleError, "分叉"):
            self.service.update()
        self.assertEqual(head, git(self.root, "rev-parse", "HEAD"))
        self.assertFalse(any(c[:2] == ("docker", "pull") for c in self.service.calls))

    def test_check_then_apply_base_only_update_still_rebuilds(self):
        self.service.registry["golang:test"] = "sha256:" + "9" * 64
        self.service.update(check_only=True)
        self.service.calls.clear()
        self.service.update()
        self.assertTrue(any(c[:2] == ("compose", "build") for c in self.service.calls))
        self.assert_preserved()

    def test_registry_failure_keeps_code_and_containers(self):
        old = git(self.root, "rev-parse", "HEAD")
        self.source_update()
        self.service.fail_pull = True
        self.service.images.pop("tiago2/cap:latest")
        with self.assertRaisesRegex(LifecycleError, "registry"):
            self.service.update()
        self.assertEqual(old, git(self.root, "rev-parse", "HEAD"))
        self.assertFalse(any(c[:2] == ("compose", "up") for c in self.service.calls))
        self.assert_preserved()

    def test_database_backup_failure_does_not_merge_or_restart(self):
        old = git(self.root, "rev-parse", "HEAD")
        self.source_update()
        with patch.dict(os.environ, {"DUMP_FAIL": "1"}):
            with self.assertRaisesRegex(LifecycleError, "数据库备份失败"):
                self.service.update()
        self.assertEqual(old, git(self.root, "rev-parse", "HEAD"))
        self.assertFalse(any(c[:2] == ("compose", "up") for c in self.service.calls))
        self.assert_preserved()

    def test_build_failure_leaves_running_containers_and_cleanup_inventory(self):
        self.source_update()
        self.service.fail_build = True
        with self.assertRaisesRegex(LifecycleError, "升级未完成"):
            self.service.update()
        self.assertFalse(any(c[:2] == ("compose", "up") for c in self.service.calls))
        self.assertEqual(5, len(self.service.containers))
        self.assertIn("sha256:" + "a" * 64, self.service.state()["managed_image_ids"])
        self.assert_preserved()

    def test_uninstall_complete_removes_source_and_owned_resources(self):
        self.service.uninstall(yes=True)
        self.assertFalse(self.root.exists())
        self.assertEqual([], self.service.containers)
        self.assertEqual([], self.service.volumes)
        self.assertEqual([], self.service.networks)
        self.assertFalse(any("external-user-volume" in c for c in self.service.calls))
        self.assertFalse(any(c[:3] == ("docker", "system", "prune") for c in self.service.calls))

    def test_uninstall_shared_image_is_retained_and_keep_source_removes_secrets(self):
        shared = self.service.images["mysql:8.4"]
        self.service.shared.add(shared)
        backup = self.root / ".shortlink-backups/old"
        backup.mkdir(parents=True)
        (backup / "secret").write_text("secret")
        self.service.uninstall(yes=True, keep_source=True)
        self.assertTrue((self.root / "go.mod").is_file())
        self.assertFalse((self.root / ".env").exists())
        self.assertFalse((self.root / "configs/config.yaml").exists())
        self.assertFalse(backup.exists())
        self.assertEqual(shared, self.service.images["mysql:8.4"])
        self.assertFalse(any(c[:2] == ("docker", "image") and "rm" in c and shared in c for c in self.service.calls))

    def test_uninstall_failure_preserves_local_files_for_retry(self):
        self.service.fail_volume = True
        with self.assertRaisesRegex(LifecycleError, "volume busy"):
            self.service.uninstall(yes=True)
        self.assertTrue(self.root.exists())
        self.assert_preserved()

    def test_custom_backup_directory_is_cleaned_when_keeping_source(self):
        self.source_update()
        with patch.dict(os.environ, {"SHORTLINK_UPGRADE_BACKUP_DIR": ".shortlink-backups/custom"}):
            self.service.update()
        self.assertTrue((self.root / ".shortlink-backups/custom").is_dir())
        self.service.uninstall(yes=True, keep_source=True)
        self.assertFalse((self.root / ".shortlink-backups/custom").exists())

    def test_moved_installation_requires_explicit_project(self):
        state = self.service.state()
        state["root"] = "/previous/location"
        self.service.state_file.write_text(json.dumps(state))
        with self.assertRaisesRegex(LifecycleError, "其他安装目录"):
            self.service.state()
        self.service.explicit_project = True
        self.assertEqual("shortlink", self.service.state()["project"])

    def test_uninstall_without_env_uses_labels_and_state(self):
        (self.root / ".env").unlink()
        self.service.uninstall(yes=True)
        self.assertFalse(self.root.exists())

    def test_cancel_uninstall_performs_no_mutation(self):
        with patch("builtins.input", return_value="no"):
            self.service.uninstall()
        self.assertEqual(5, len(self.service.containers))
        self.assert_preserved()

    def test_project_name_collision_refuses_other_installation(self):
        self.service.containers[0]["Config"]["Labels"]["com.docker.compose.project.working_dir"] = "/other/project"
        with self.assertRaisesRegex(LifecycleError, "其他安装目录"):
            self.service.uninstall(yes=True)
        self.assertEqual(5, len(self.service.containers))
        self.assert_preserved()

    def test_external_configuration_refused_before_docker_removal(self):
        self.service.config_file = self.area / "external.yaml"
        with self.assertRaisesRegex(LifecycleError, "安装目录外"):
            self.service.uninstall(yes=True, keep_source=True)
        self.assertEqual([], self.service.calls)

    def test_backup_parent_cannot_be_source_root(self):
        self.source_update()
        with patch.dict(os.environ, {"SHORTLINK_UPGRADE_BACKUP_DIR": "."}):
            with self.assertRaisesRegex(LifecycleError, "独立子目录"):
                self.service.update()
        self.assert_preserved()

    def test_backup_outside_private_tree_is_rejected(self):
        self.source_update()
        with patch.dict(os.environ, {"SHORTLINK_UPGRADE_BACKUP_DIR": "untracked-backups"}):
            with self.assertRaisesRegex(LifecycleError, ".shortlink-backups"):
                self.service.update()
        self.assertFalse((self.root / "untracked-backups").exists())

    def test_shared_worktree_source_removal_is_refused(self):
        fake_root = self.area / "worktree"
        fake_root.mkdir()
        for name in ["go.mod", "deploy.sh", "Dockerfile", "docker-compose.yml"]:
            (fake_root / name).write_text((self.root / name).read_text())
        (fake_root / ".git").write_text("gitdir: /shared/git")
        with self.assertRaisesRegex(LifecycleError, "共享 Git worktree"):
            Lifecycle(fake_root).validate_source_removal()

    def test_operation_lock_rejects_simultaneous_mutation(self):
        with module.operation_lock(self.root):
            with self.assertRaisesRegex(LifecycleError, "正在运行"):
                with module.operation_lock(self.root):
                    pass

    def test_health_gate_checks_services_and_public_config(self):
        response = io.StringIO('{"code":200,"data":{"release_version":"1.5"}}')
        response.status = 200
        with patch.object(module, "urlopen", return_value=response) as request:
            Lifecycle.wait_ready(self.service, self.service.config, timeout=0)
        request.assert_called_once_with("http://127.0.0.1:8080/api/config", timeout=5)

    def test_health_gate_failure_does_not_report_success(self):
        self.service.containers[0]["State"]["Health"]["Status"] = "unhealthy"
        with self.assertRaisesRegex(LifecycleError, "未通过健康检查"):
            Lifecycle.wait_ready(self.service, self.service.config, timeout=0)

    def test_parse_all_stages_and_arg_images(self):
        text = "ARG GO_IMAGE=golang:1\nFROM $GO_IMAGE AS builder\nFROM builder AS tools\nFROM --platform=$BUILDPLATFORM alpine:3 AS final\n"
        self.assertEqual({"golang:1", "alpine:3"}, Lifecycle.build_images(text))


class EntryPointTests(unittest.TestCase):
    def test_shell_entrypoints_and_version(self):
        for name in ["manage.sh", "deploy.sh", "update.sh", "uninstall.sh"]:
            subprocess.run(["bash", "-n", str(SOURCE_ROOT / name)], check=True)
        version = subprocess.check_output(["bash", str(SOURCE_ROOT / "manage.sh"), "version"], text=True).strip()
        self.assertEqual("1.5", version)
        result = subprocess.run(["bash", str(SOURCE_ROOT / "manage.sh")], input="0\n", text=True, capture_output=True)
        self.assertEqual(0, result.returncode)
        self.assertIn("完整卸载", result.stdout)

    def test_install_action_calls_installer_under_operation_lock(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "deploy.sh").write_text('#!/bin/bash\nprintf "%s" "$1" > installed-action\n')
            with patch.object(module, "__file__", str(root / "scripts/lifecycle.py")), patch.object(module.sys, "argv", ["lifecycle.py", "install"]):
                self.assertEqual(0, module.main())
            self.assertEqual("--install-internal", (root / "installed-action").read_text())

    def test_menu_dispatches_only_selected_script_and_forwards_args(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "manage.sh").write_text((SOURCE_ROOT / "manage.sh").read_text())
            (root / "VERSION").write_text("1.5\n")
            for name in ["deploy.sh", "update.sh", "uninstall.sh"]:
                (root / name).write_text('#!/bin/bash\nprintf "%s\\n" "' + name + ' $*"\n')
            for selection, expected in [("1", "deploy.sh install"), ("2", "update.sh"), ("3", "uninstall.sh")]:
                result = subprocess.run(["bash", str(root / "manage.sh")], input=selection + "\n", text=True, capture_output=True, check=True)
                self.assertIn(expected, result.stdout)
            result = subprocess.check_output(["bash", str(root / "manage.sh"), "update", "--check"], text=True)
            self.assertIn("update.sh --check", result)

    def test_version_defaults_and_frontend_dist_are_consistent(self):
        self.assertIn('const Default = "1.5"', (SOURCE_ROOT / "internal/version/version.go").read_text())
        self.assertIn('ARG APP_VERSION=1.5', (SOURCE_ROOT / "Dockerfile").read_text())
        self.assertEqual((SOURCE_ROOT / "web/admin/index.html").read_bytes(), (SOURCE_ROOT / "web/admin/dist/index.html").read_bytes())
        self.assertNotIn("BETA2.0-ALPHA", (SOURCE_ROOT / "web/admin/index.html").read_text())


if __name__ == "__main__":
    unittest.main()
