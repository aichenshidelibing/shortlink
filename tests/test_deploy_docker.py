"""Exercise deployment naming and preflight checks without starting Docker services."""
import json
import os
import pathlib
import shutil
import subprocess
import tempfile
import unittest


ROOT = pathlib.Path(__file__).resolve().parents[1]
SOURCE = (ROOT / "deploy.sh").read_text()
NAME_HELPER = SOURCE[SOURCE.index("compose_project_name() {"):SOURCE.index("mysql_data_volume_exists() {")]
BUILDX_HELPER = SOURCE[SOURCE.index("ensure_buildx() {"):SOURCE.index("ensure_docker() {")]
DOCKER = shutil.which("docker")
HAS_COMPOSE = bool(DOCKER) and subprocess.run(
    [DOCKER, "compose", "version"], capture_output=True, timeout=15,
).returncode == 0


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

    def test_available_buildx_is_accepted(self):
        result = self.shell(
            'docker() { [ "$*" = "buildx version" ]; }\n' + BUILDX_HELPER,
            "ensure_buildx",
        )
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_missing_buildx_stops_before_writing_configuration(self):
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory)
            installer = SOURCE[:SOURCE.rindex('case "${1:-}" in')]
            (root / "deploy.sh").write_text(installer + "\nmain\n")
            (root / "VERSION").write_text("test\n")
            (root / ".env").write_text("ORIGINAL_VALUE=preserve-me\n")
            (root / "bin").mkdir()
            docker = root / "bin" / "docker"
            docker.write_text(
                '#!/usr/bin/env bash\n'
                'printf \'%s\\n\' "$*" >> "$MOCK_DOCKER_LOG"\n'
                'if [ "$*" = "compose version" ]; then exit 0; fi\n'
                'exit 1\n'
            )
            docker.chmod(0o755)
            log = root / "docker.log"
            env = dict(
                os.environ, PATH=str(root / "bin") + os.pathsep + os.environ["PATH"],
                MOCK_DOCKER_LOG=str(log), SHORTLINK_ENV_FILE=".env",
                SHORTLINK_SKIP_DOCKER_MIRROR="true", SHORTLINK_SKIP_IMAGE_PULLS="true",
            )
            result = subprocess.run(
                ["bash", str(root / "deploy.sh")], cwd=root, env=env,
                stdin=subprocess.DEVNULL, text=True, capture_output=True, timeout=10,
            )
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("docker-buildx-plugin", result.stderr)
            self.assertIn("docker-buildx", result.stderr)
            self.assertEqual((root / ".env").read_text(), "ORIGINAL_VALUE=preserve-me\n")
            self.assertEqual(log.read_text().splitlines(), ["compose version", "buildx version"])
            self.assertFalse((root / "configs").exists())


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


if __name__ == "__main__":
    unittest.main()
