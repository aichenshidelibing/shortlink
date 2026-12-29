"""Exercise deployment naming and preflight checks without starting Docker services."""
import json
import os
import pathlib
import shutil
import subprocess
import sys
import tempfile
import unittest


ROOT = pathlib.Path(__file__).resolve().parents[1]
SOURCE = (ROOT / "deploy.sh").read_text()
NAME_HELPER = SOURCE[SOURCE.index("compose_project_name() {"):SOURCE.index("mysql_data_volume_exists() {")]
BUILDX_HELPER = SOURCE[SOURCE.index("ensure_buildx() {"):SOURCE.index("ensure_docker() {")]
SAFELINE_HELPER = (
    SOURCE[SOURCE.index("validate_port() {"):SOURCE.index("detect_compose() {")]
    + "\ngencode() { printf '123456'; }\n"
    + SOURCE[SOURCE.index("validate_ipv4() {"):SOURCE.index("configure_http_bind() {")]
)
DOCKER = shutil.which("docker")
HAS_COMPOSE = bool(DOCKER) and subprocess.run(
    [DOCKER, "compose", "version"], capture_output=True, timeout=15,
).returncode == 0
BASH = shutil.which("bash")


MOCK_COMMAND = r'''
import json
import os
from pathlib import Path
import sys

state_file = Path(os.environ["MOCK_STATE"])
state = json.loads(state_file.read_text())

def dispatch(name, args, via_sudo=False):
    with open(os.environ["MOCK_LOG"], "a") as handle:
        handle.write(json.dumps({"command": name, "args": args, "via_sudo": via_sudo}) + "\n")
    if name == "sudo":
        if not args or args[0] not in ("apt-get", "dnf", "yum"):
            return 98
        return dispatch(args[0], args[1:], True)
    if name == "id":
        print(state["uid"])
        return 0
    if name == "docker":
        if args == ["buildx", "version"]:
            if state["available"]:
                print("github.com/docker/buildx v" + state["version"])
                return 0
            return 1
        if args == ["compose", "version"]:
            return 0
        return 97
    if name == "dpkg-query":
        if args[-1:] == ["docker.io"] and state["distro_docker"]:
            print("install ok installed", end="")
            return 0
        return 1
    if name in ("apt-get", "dnf", "yum"):
        if args[0] == "update":
            return state["update_status"]
        if args[0] == "install" and args[-1] == state["successful_package"]:
            if state["usable_after_install"]:
                state["available"] = True
                state["version"] = state["installed_version"]
                state_file.write_text(json.dumps(state))
            return 0
        return 100
    if name == "curl":
        output = args[args.index("-o") + 1] if "-o" in args else None
        if output:
            Path(output).write_bytes(b"mock-buildx")
        if state.get("official_download"):
            state["available"] = True
            state["version"] = state["installed_version"]
            state_file.write_text(json.dumps(state))
            return 0
        return 1
    return 96

raise SystemExit(dispatch(Path(sys.argv[0]).name, sys.argv[1:]))
'''


class BuildxSandbox:
    """Expose only mock package managers, never the host's package installation tools."""

    def __init__(self, *, managers=("apt-get",), sudo=False, **overrides):
        self.temporary = tempfile.TemporaryDirectory()
        self.root = pathlib.Path(self.temporary.name)
        self.bin = self.root / "bin"
        self.bin.mkdir()
        state = dict(uid=0, available=False, version="0.17.0", installed_version="0.17.0",
                     distro_docker=False, update_status=0, successful_package="docker-buildx-plugin",
                     usable_after_install=True, official_download=False)
        state.update(overrides)
        self.state_file = self.root / "state.json"
        self.state_file.write_text(json.dumps(state))
        self.log = self.root / "commands.jsonl"
        commands = ["docker", "id", "dpkg-query", "git", "curl", "openssl", *managers]
        if sudo:
            commands.append("sudo")
        for name in commands:
            command = self.bin / name
            command.write_text("#!" + sys.executable + "\n" + MOCK_COMMAND)
            command.chmod(0o755)
        # These tools only read local files or run the script's Python version check.
        for name, executable in (("python3", sys.executable), ("dirname", shutil.which("dirname")),
                                 ("cat", shutil.which("cat")), ("install", shutil.which("install")),
                                 ("mkdir", shutil.which("mkdir")), ("mktemp", shutil.which("mktemp")),
                                 ("rm", shutil.which("rm")), ("uname", shutil.which("uname")),
                                 ("tr", shutil.which("tr"))):
            (self.bin / name).symlink_to(executable)
        self.env = dict(os.environ, PATH=str(self.bin), MOCK_STATE=str(self.state_file),
                        MOCK_LOG=str(self.log), SHORTLINK_ENV_FILE=".env",
                        SHORTLINK_SKIP_DOCKER_MIRROR="true", SHORTLINK_SKIP_IMAGE_PULLS="true")
        self.env.pop("BASH_ENV", None)

    def __enter__(self):
        return self

    def __exit__(self, *args):
        self.temporary.cleanup()

    def calls(self, command=None):
        calls = [json.loads(line) for line in self.log.read_text().splitlines()] if self.log.exists() else []
        return calls if command is None else [item for item in calls if item["command"] == command]

    def installed_packages(self, command="apt-get"):
        return [call["args"][-1] for call in self.calls(command) if call["args"][0] == "install"]

    def run_helper(self):
        return subprocess.run(
            [BASH, "-c", "set -e\n" + BUILDX_HELPER + '\nensure_buildx\nprintf "continued"\n'],
            cwd=self.root, env=self.env, text=True, capture_output=True, timeout=15,
        )

    def run_installer(self):
        installer = SOURCE[:SOURCE.rindex('case "${1:-}" in')]
        (self.root / "deploy.sh").write_text(installer + "\nmain\n")
        (self.root / "VERSION").write_text("test\n")
        (self.root / ".env").write_text("ORIGINAL_VALUE=preserve-me\n")
        return subprocess.run(
            [BASH, str(self.root / "deploy.sh")], cwd=self.root, env=self.env,
            stdin=subprocess.DEVNULL, text=True, capture_output=True, timeout=15,
        )


class DeploymentHelpers(unittest.TestCase):
    def shell(self, source, command, **overrides):
        env = dict(os.environ, COMPOSE_PROJECT_NAME="", **overrides)
        return subprocess.run(
            ["bash", "-c", "set -e\n" + source + "\n" + command],
            env=env, text=True, capture_output=True, timeout=10,
        )

    def test_directory_name_does_not_gain_underscore(self):
        for name in ("shortlink", "ShortLink", "my_project", "my-project"):
            with self.subTest(name=name):
                result = self.shell(NAME_HELPER, "compose_project_name", SCRIPT_DIR="/srv/" + name)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(result.stdout, name.lower())

    def test_existing_project_and_volume_names_are_preserved(self):
        for name in ("shortlink_", "test__", "custom-project"):
            with self.subTest(name=name):
                env = dict(os.environ, COMPOSE_PROJECT_NAME=name, SCRIPT_DIR="/srv/shortlink")
                result = subprocess.run(
                    ["bash", "-c", "set -e\n" + NAME_HELPER + "\nmysql_data_volume_name"],
                    env=env, text=True, capture_output=True, timeout=10,
                )
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(result.stdout, name + "_mysql-data")


class BuildxInstallation(unittest.TestCase):
    def assert_ready(self, result):
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(result.stdout.endswith("continued"), result.stdout)

    def test_available_buildx_does_not_install_packages(self):
        with BuildxSandbox(available=True) as sandbox:
            self.assert_ready(sandbox.run_helper())
            self.assertEqual([(call["command"], call["args"]) for call in sandbox.calls()],
                             [("docker", ["buildx", "version"])])

    def test_buildx_version_at_minimum_does_not_install_packages(self):
        with BuildxSandbox(available=True, version="0.17.0") as sandbox:
            self.assert_ready(sandbox.run_helper())
            self.assertEqual(sandbox.calls("apt-get"), [])

    def test_buildx_version_above_minimum_does_not_install_packages(self):
        with BuildxSandbox(available=True, version="0.20.1") as sandbox:
            self.assert_ready(sandbox.run_helper())
            self.assertEqual(sandbox.calls("apt-get"), [])

    def test_old_buildx_is_upgraded_and_rechecked(self):
        with BuildxSandbox(available=True, version="0.13.1", installed_version="0.17.0") as sandbox:
            self.assert_ready(sandbox.run_helper())
            self.assertEqual(sandbox.installed_packages(), ["docker-buildx-plugin"])
            self.assertGreaterEqual(len(sandbox.calls("docker")), 2)

    def test_old_package_is_replaced_by_official_release_when_still_too_old(self):
        with BuildxSandbox(available=True, version="0.13.1", installed_version="0.17.0",
                           usable_after_install=False, official_download=True) as sandbox:
            sandbox.env["SHORTLINK_BUILDX_PLUGIN_DIR"] = str(sandbox.root / "plugins")
            self.assert_ready(sandbox.run_helper())
            self.assertEqual(sandbox.installed_packages(), ["docker-buildx-plugin", "docker-buildx"])
            self.assertTrue((sandbox.root / "plugins" / "docker-buildx").exists())

    def test_old_buildx_and_failed_upgrade_stops_before_compose(self):
        with BuildxSandbox(available=True, version="0.13.1", usable_after_install=False) as sandbox:
            result = sandbox.run_installer()
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual((sandbox.root / ".env").read_text(), "ORIGINAL_VALUE=preserve-me\n")
            docker_calls = [call["args"] for call in sandbox.calls("docker")]
            self.assertIn(["compose", "version"], docker_calls)
            self.assertFalse(any("up" in args or "down" in args for args in docker_calls))

    def test_root_installs_official_apt_package_without_sudo(self):
        with BuildxSandbox() as sandbox:
            self.assert_ready(sandbox.run_helper())
            self.assertFalse((sandbox.bin / "sudo").exists())
            self.assertEqual(sandbox.installed_packages(), ["docker-buildx-plugin"])
            install = next(call for call in sandbox.calls("apt-get") if call["args"][0] == "install")
            self.assertIn("--no-remove", install["args"])
            self.assertIn("--no-install-recommends", install["args"])
            self.assertFalse(install["via_sudo"])
            self.assertEqual(len(sandbox.calls("docker")), 2)

    def test_distro_docker_prefers_distro_apt_package(self):
        with BuildxSandbox(distro_docker=True, successful_package="docker-buildx") as sandbox:
            self.assert_ready(sandbox.run_helper())
            self.assertEqual(sandbox.installed_packages(), ["docker-buildx"])

    def test_apt_falls_back_to_other_package_name(self):
        for distro, fallback in ((False, "docker-buildx"), (True, "docker-buildx-plugin")):
            with self.subTest(distro=distro), BuildxSandbox(
                    distro_docker=distro, successful_package=fallback) as sandbox:
                self.assert_ready(sandbox.run_helper())
                first = "docker-buildx" if distro else "docker-buildx-plugin"
                self.assertEqual(sandbox.installed_packages(), [first, fallback])

    def test_nonroot_uses_sudo_for_package_manager(self):
        with BuildxSandbox(uid=1000, sudo=True) as sandbox:
            self.assert_ready(sandbox.run_helper())
            self.assertTrue(sandbox.calls("sudo"))
            self.assertTrue(all(call["via_sudo"] for call in sandbox.calls("apt-get")))

    def test_nonroot_without_sudo_does_not_run_package_manager(self):
        with BuildxSandbox(uid=1000) as sandbox:
            result = sandbox.run_helper()
            self.assertNotEqual(result.returncode, 0)
            self.assertFalse(sandbox.calls("apt-get"))
            self.assertIn("root", result.stderr)

    def test_rpm_package_managers_install_and_verify(self):
        for manager in ("dnf", "yum"):
            with self.subTest(manager=manager), BuildxSandbox(managers=(manager,)) as sandbox:
                self.assert_ready(sandbox.run_helper())
                self.assertEqual(sandbox.installed_packages(manager), ["docker-buildx-plugin"])
                self.assertIn("-y", sandbox.calls(manager)[0]["args"])
                self.assertEqual(len(sandbox.calls("docker")), 2)

    def test_rpm_package_managers_try_distribution_fallback(self):
        for manager in ("dnf", "yum"):
            with self.subTest(manager=manager), BuildxSandbox(
                    managers=(manager,), successful_package="docker-buildx") as sandbox:
                self.assert_ready(sandbox.run_helper())
                self.assertEqual(sandbox.installed_packages(manager), ["docker-buildx-plugin", "docker-buildx"])

    def test_apt_uses_cached_indexes_if_update_fails(self):
        with BuildxSandbox(update_status=100) as sandbox:
            self.assert_ready(sandbox.run_helper())
            self.assertEqual(sandbox.calls("apt-get")[0]["args"][0], "update")
            self.assertEqual(sandbox.installed_packages(), ["docker-buildx-plugin"])

    def test_failed_package_installation_is_reported(self):
        with BuildxSandbox(successful_package=None) as sandbox:
            result = sandbox.run_helper()
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(sandbox.installed_packages(), ["docker-buildx-plugin", "docker-buildx"])
            self.assertIn("docker-buildx", result.stderr)

    def test_successful_package_command_requires_working_plugin(self):
        with BuildxSandbox(usable_after_install=False) as sandbox:
            result = sandbox.run_helper()
            self.assertNotEqual(result.returncode, 0)
            self.assertGreaterEqual(len(sandbox.calls("docker")), 2)
            self.assertFalse(json.loads(sandbox.state_file.read_text())["available"])

    def test_unsupported_package_manager_is_reported(self):
        with BuildxSandbox(managers=()) as sandbox:
            result = sandbox.run_helper()
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("docker-buildx", result.stderr)
            self.assertFalse(sandbox.calls("apt-get"))

    def test_failed_auto_install_stops_before_writing_configuration(self):
        with BuildxSandbox(successful_package=None) as sandbox:
            result = sandbox.run_installer()
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual((sandbox.root / ".env").read_text(), "ORIGINAL_VALUE=preserve-me\n")
            self.assertFalse((sandbox.root / "configs").exists())
            docker_calls = [call["args"] for call in sandbox.calls("docker")]
            self.assertIn(["compose", "version"], docker_calls)
            self.assertFalse(any("up" in args or "down" in args for args in docker_calls))
            self.assertEqual(sandbox.installed_packages(), ["docker-buildx-plugin", "docker-buildx"])


@unittest.skipUnless(HAS_COMPOSE, "Docker Compose CLI is not installed")
class ComposeImageNames(unittest.TestCase):
    def test_image_names_and_resource_names(self):
        compose = (ROOT / "docker-compose.yml").read_text()
        before = "".join(
            line for line in compose.splitlines(keepends=True)
            if not line.strip().startswith('image: "shortlink-app:')
        )
        self.assertNotEqual(before, compose, "The app must have an explicit image reference")
        with tempfile.TemporaryDirectory() as directory:
            temporary = pathlib.Path(directory)
            old_compose = temporary / "before.yml"
            old_compose.write_text(before)
            env_file = temporary / "empty.env"
            env_file.touch()
            env = dict(os.environ)
            for key in ("COMPOSE_PROJECT_NAME", "COMPOSE_FILE", "COMPOSE_ENV_FILES"):
                env.pop(key, None)
            for key in ("ADMIN_PASSWORD", "ENCRYPTION_KEY", "DB_PASSWORD",
                        "DB_ROOT_PASSWORD", "REDIS_PASSWORD", "CAP_ADMIN_KEY"):
                env[key] = "test-only-value"

            def config(path, project, explicit):
                test_env = dict(env)
                command = [DOCKER, "compose", "--project-directory", str(ROOT),
                           "--env-file", str(env_file), "-f", str(path)]
                if project is not None:
                    if explicit:
                        command += ["--project-name", project]
                    else:
                        test_env["COMPOSE_PROJECT_NAME"] = project
                result = subprocess.run(
                    command + ["config", "--format", "json"], env=test_env,
                    text=True, capture_output=True, timeout=15,
                )
                self.assertEqual(result.returncode, 0, result.stderr)
                return json.loads(result.stdout)

            for project, explicit in ((None, False), ("shortlink_", False),
                                      ("test__", False), ("explicit_", True)):
                with self.subTest(project=project, explicit=explicit):
                    old = config(old_compose, project, explicit)
                    new = config(ROOT / "docker-compose.yml", project, explicit)
                    image = new["services"]["app"].pop("image")
                    self.assertEqual(image, "shortlink-app:" + new["name"])
                    self.assertEqual(new, old, "Changing the image must preserve volumes, networks and service settings")
                    # A nonexistent socket guarantees no Docker resource can be changed.
                    result = subprocess.run(
                        [DOCKER, "--host", "unix://" + str(temporary / "absent.sock"),
                         "image", "tag", "missing-source:local", image],
                        text=True, capture_output=True, timeout=10,
                    )
                    self.assertNotEqual(result.returncode, 0)
                    self.assertNotIn("invalid reference format", result.stderr)


class SafeLineNetworkDetection(unittest.TestCase):
    def run_safeline(self, script, *, extra_bin=None):
        env = dict(os.environ)
        env.pop("BASH_ENV", None)
        if extra_bin is not None:
            env["PATH"] = str(extra_bin) + ":" + env.get("PATH", "")
        return subprocess.run(
            [BASH, "-c", "set -e\n" + SAFELINE_HELPER + "\n" + script],
            env=env, text=True, capture_output=True, timeout=15,
        )

    def test_ipv4_validation_and_safeline_blacklist(self):
        for ip in ("172.30.0.1", "172.22.222.1", "172.17.0.1", "10.0.0.1", "192.168.1.10"):
            with self.subTest(valid_ip=ip):
                res = self.run_safeline(f'validate_ipv4 "{ip}" && ! is_safeline_invalid_ip "{ip}"')
                self.assertEqual(res.returncode, 0, res.stderr)

        for bad in ("0.0.0.0", "127.0.0.1", "127.0.1.1", "169.254.1.1", "::1", ""):
            with self.subTest(disallowed_ip=bad):
                res = self.run_safeline(f'is_safeline_invalid_ip "{bad}"')
                self.assertEqual(res.returncode, 0, res.stderr)

        for malformed in ("256.0.0.1", "172.30.0", "not-an-ip"):
            with self.subTest(malformed=malformed):
                res = self.run_safeline(f'! validate_ipv4 "{malformed}"')
                self.assertEqual(res.returncode, 0, res.stderr)

    def test_detect_safeline_container_prefers_tengine(self):
        with tempfile.TemporaryDirectory() as tmp:
            bindir = pathlib.Path(tmp)
            mock_docker = bindir / "docker"
            mock_docker.write_text(
                "#!/usr/bin/env bash\n"
                'if [ "$1" = "ps" ]; then printf "safeline-mgt\\nsafeline-tengine\\nredis\\n"; exit 0; fi\n'
                "exit 1\n"
            )
            mock_docker.chmod(0o755)
            res = self.run_safeline("detect_safeline_container", extra_bin=bindir)
            self.assertEqual(res.returncode, 0, res.stderr)
            self.assertEqual(res.stdout.strip(), "safeline-tengine")

    def test_collect_candidates_prioritizes_safeline_gateway_and_excludes_loopback(self):
        with tempfile.TemporaryDirectory() as tmp:
            bindir = pathlib.Path(tmp)
            mock_docker = bindir / "docker"
            mock_docker.write_text(
                "#!/usr/bin/env bash\n"
                'case "$1" in\n'
                '  inspect) echo "172.22.222.1 127.0.0.1" ;;\n'
                '  network)\n'
                '    if [ "$2" = "ls" ]; then printf "safeline-ce\\nbridge\\n"\n'
                '    elif [ "$5" = "safeline-ce" ]; then echo "172.30.0.1"\n'
                '    else echo "172.17.0.1"\n'
                '    fi ;;\n'
                'esac\n'
            )
            mock_docker.chmod(0o755)
            mock_ip = bindir / "ip"
            mock_ip.write_text(
                "#!/usr/bin/env bash\n"
                'printf "1: lo inet 127.0.0.1/8\\n2: eth0 inet 93.184.216.34/24\\n3: eth1 inet 10.0.0.5/24\\n4: bad inet 0.0.0.0/0\\n"\n'
            )
            mock_ip.chmod(0o755)
            res = self.run_safeline("collect_safeline_candidate_ips safeline-tengine", extra_bin=bindir)
            self.assertEqual(res.returncode, 0, res.stderr)
            ips = res.stdout.strip().splitlines()
            self.assertEqual(ips, ["172.22.222.1", "172.30.0.1", "172.17.0.1", "10.0.0.5", "93.184.216.34"])
            self.assertNotIn("127.0.0.1", ips)
            self.assertNotIn("0.0.0.0", ips)

    def test_find_safeline_listen_ip_live_probe_and_fallback(self):
        # Discover a real non-loopback IPv4 on this host if present so we can exercise
        # the actual Python socket bind + HTTP probe handshake end-to-end.
        probe = self.run_safeline("collect_safeline_candidate_ips ''")
        host_ips = [line.strip() for line in probe.stdout.splitlines() if line.strip()]
        bindable_ip = None
        for ip in host_ips:
            if self.run_safeline(f'host_can_bind_ipv4 "{ip}"').returncode == 0:
                bindable_ip = ip
                break
        if not bindable_ip:
            self.skipTest("no non-loopback bindable IPv4 interface on test host")

        with tempfile.TemporaryDirectory() as tmp:
            bindir = pathlib.Path(tmp)
            mock_docker = bindir / "docker"
            # Mock docker: container exists, returns an unbindable fake IP first then the real bindable_ip;
            # docker exec runs the probe shell snippet locally to verify the nonce handshake.
            mock_docker.write_text(
                "#!/usr/bin/env bash\n"
                'case "$1" in\n'
                '  ps) echo "safeline-tengine" ;;\n'
                f'  inspect) echo "198.51.100.254 {bindable_ip}" ;;\n'
                '  network)\n'
                '    if [ "$2" = "ls" ]; then echo "bridge"; else echo ""; fi ;;\n'
                '  exec)\n'
                '    shift 2\n'
                '    exec "$@" ;;\n'
                'esac\n'
            )
            mock_docker.chmod(0o755)
            res = self.run_safeline("find_safeline_listen_ip", extra_bin=bindir)
            self.assertEqual(res.returncode, 0, res.stderr)
            self.assertEqual(res.stdout.strip(), bindable_ip)

            # When docker exec fails (e.g. firewall blocks container), exit code 2 returns fallback bindable IP.
            mock_docker.write_text(
                "#!/usr/bin/env bash\n"
                'case "$1" in\n'
                '  ps) echo "safeline-tengine" ;;\n'
                f'  inspect) echo "{bindable_ip}" ;;\n'
                '  network) echo "" ;;\n'
                '  exec) exit 1 ;;\n'
                'esac\n'
            )
            mock_docker.chmod(0o755)
            res = self.run_safeline("set +e; ip=$(find_safeline_listen_ip); rc=$?; printf '%s:%s' \"$rc\" \"$ip\"", extra_bin=bindir)
            self.assertEqual(res.returncode, 0, res.stderr)
            self.assertEqual(res.stdout.strip(), f"2:{bindable_ip}")


if __name__ == "__main__":
    unittest.main()
