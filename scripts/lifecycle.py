#!/usr/bin/env python3
"""Project-scoped Shortlink update/uninstall operations; Python standard library only."""
import argparse
import contextlib
import fcntl
import gzip
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import time
from datetime import datetime, timezone
from urllib.error import URLError
from urllib.request import urlopen


class LifecycleError(RuntimeError):
    pass


class Lifecycle:
    def __init__(self, root, project=None):
        self.root = Path(root).resolve()
        self.env_file = self.local_path(os.environ.get("SHORTLINK_ENV_FILE", ".env"))
        self.config_file = self.local_path(os.environ.get("SHORTLINK_CONFIG_FILE", "configs/config.yaml"))
        self.state_file = self.root / ".shortlink-state.json"
        self.project = project
        self.explicit_project = bool(project)
        self.backup_path = None

    def local_path(self, value):
        path = Path(value)
        return path if path.is_absolute() else self.root / path

    def run(self, args, *, capture=True, check=True, **kwargs):
        result = subprocess.run(args, cwd=self.root, text=True,
                                stdout=subprocess.PIPE if capture else None,
                                stderr=subprocess.PIPE if capture else None, **kwargs)
        if check and result.returncode:
            # Never include compose config or environment values in diagnostics.
            raise LifecycleError("命令失败（退出码 %s）：%s" % (result.returncode, " ".join(map(str, args))))
        return result

    def git(self, *args, **kwargs):
        return self.run(["git", *args], **kwargs)

    def docker(self, *args, **kwargs):
        return self.run(["docker", *args], **kwargs)

    def compose(self, *args, compose_file=None, **kwargs):
        command = ["docker", "compose", "--project-directory", str(self.root),
                   "--env-file", str(self.env_file)]
        if self.project:
            command += ["--project-name", self.project]
        command += ["-f", str(compose_file or self.root / "docker-compose.yml"), *args]
        return self.run(command, **kwargs)

    def state(self):
        if not self.state_file.exists():
            return {}
        try:
            value = json.loads(self.state_file.read_text())
            if isinstance(value, dict) and (value.get("root") == str(self.root) or
                                            (self.explicit_project and value.get("project") == self.project)):
                return value
        except (ValueError, OSError):
            pass
        raise LifecycleError("部署状态文件无效或属于其他安装目录，请核查 .shortlink-state.json")

    def version(self, revision=None):
        if revision:
            result = self.git("show", revision + ":VERSION", check=False)
            return result.stdout.strip() if result.returncode == 0 else "legacy"
        path = self.root / "VERSION"
        return path.read_text().strip() if path.exists() else "legacy"

    def require_docker(self):
        if shutil.which("docker") is None:
            raise LifecycleError("未找到 Docker，请先安装 Docker 并启动服务")
        self.docker("info", "--format", "{{.ServerVersion}}")

    def configuration(self, compose_file=None):
        result = self.compose("config", "--format", "json", compose_file=compose_file)
        try:
            config = json.loads(result.stdout)
        except ValueError as exc:
            raise LifecycleError("需要支持 config --format json 的 Docker Compose v2") from exc
        if not isinstance(config.get("services"), dict):
            raise LifecycleError("Compose 配置缺少 services")
        return config

    def resolve_project(self, config=None):
        name = self.project or (config or {}).get("name")
        if not name:
            names = self.docker("ps", "-a", "--filter",
                                "label=com.docker.compose.project.working_dir=" + str(self.root),
                                "--format", '{{.Label "com.docker.compose.project"}}').stdout.split()
            names = sorted(set(names))
            if len(names) > 1:
                raise LifecycleError("此目录对应多个 Compose 项目，请使用 --project 指定")
            name = names[0] if names else self.state().get("project")
        name = name or os.environ.get("COMPOSE_PROJECT_NAME") or re.sub(r"[^a-z0-9_-]", "", self.root.name.lower())
        if not name or not re.fullmatch(r"[a-z0-9][a-z0-9_-]*", name):
            raise LifecycleError("无法确定合法的 Compose 项目名，请使用 --project 指定")
        self.project = name
        return name

    def labelled_ids(self, kind):
        commands = {"container": ["ps", "-a"], "volume": ["volume", "ls"], "network": ["network", "ls"]}
        return self.docker(*commands[kind], "--filter", "label=com.docker.compose.project=" + self.project, "-q").stdout.split()

    def inspect_containers(self):
        ids = self.labelled_ids("container")
        if not ids:
            return []
        containers = json.loads(self.docker("container", "inspect", *ids).stdout)
        for item in containers:
            labels = item.get("Config", {}).get("Labels") or {}
            if labels.get("com.docker.compose.project") != self.project:
                raise LifecycleError("容器标签不匹配，停止操作")
            working_dir = labels.get("com.docker.compose.project.working_dir")
            if working_dir and Path(working_dir).resolve() != self.root and not self.explicit_project:
                raise LifecycleError("项目名被其他安装目录使用，停止操作；移动过目录时请核查后显式指定 --project")
        return containers

    def image_id(self, reference):
        result = self.docker("image", "inspect", "--format", "{{.Id}}", reference, check=False)
        return result.stdout.strip() if result.returncode == 0 else ""

    @staticmethod
    def build_images(dockerfile):
        args, stages, references = {}, set(), set()
        for line in dockerfile.replace("\\\n", " ").splitlines():
            arg = re.match(r"\s*ARG\s+(\w+)(?:=(\S+))?", line, re.I)
            if arg:
                args[arg[1]] = arg[2] or ""
            match = re.match(r"\s*FROM\s+(?:--platform=\S+\s+)?(\S+)(?:\s+AS\s+(\S+))?", line, re.I)
            if not match:
                continue
            reference = re.sub(r"\$\{(\w+)\}|\$(\w+)", lambda m: args.get(m[1] or m[2], ""), match[1])
            if not reference or "$" in reference:
                raise LifecycleError("无法解析 Dockerfile 的 FROM 镜像，停止更新")
            if reference.lower() != "scratch" and reference.lower() not in stages:
                references.add(reference)
            if match[2]:
                stages.add(match[2].lower())
        return references

    def image_references(self, config, dockerfile=None):
        services = config["services"]
        # Build-only app images are local artifacts, never pull them from a registry.
        runtime = {s["image"] for s in services.values() if s.get("image") and not s.get("build")}
        builds = any(s.get("build") for s in services.values())
        if dockerfile is None and builds:
            dockerfile = (self.root / "Dockerfile").read_text()
        bases = self.build_images(dockerfile or "") if builds else set()
        return runtime, bases

    def save_state(self, config, images, bases):
        old = self.state()
        containers = self.inspect_containers()
        current_ids = {item["Image"] for item in containers}
        current_ids.update(value for value in images.values() if value)
        history = set(old.get("managed_image_ids", [])) | current_ids
        state = {"schema": 1, "root": str(self.root), "project": self.project,
                 "version": self.version(), "revision": self.git("rev-parse", "HEAD").stdout.strip(),
                 "images": images, "build_bases": {ref: images[ref] for ref in bases},
                 "managed_image_ids": sorted(history), "backup_dirs": old.get("backup_dirs", []), "updated_at": datetime.now(timezone.utc).isoformat()}
        temporary = self.state_file.with_suffix(".tmp")
        with temporary.open("w") as handle:
            os.chmod(temporary, 0o600)
            json.dump(state, handle, indent=2)
            handle.write("\n")
        temporary.replace(self.state_file)

    def record(self):
        config = self.configuration()
        self.resolve_project(config)
        runtime, bases = self.image_references(config)
        images = {ref: self.image_id(ref) for ref in sorted(runtime | bases)}
        self.save_state(config, images, bases)

    def backup(self, old_sha, containers, images):
        base = self.local_path(os.environ.get("SHORTLINK_UPGRADE_BACKUP_DIR", ".shortlink-backups"))
        if base.resolve() == self.root or not base.resolve().is_relative_to(self.root):
            raise LifecycleError("备份父目录必须是安装目录内的独立子目录")
        if not base.resolve().is_relative_to(self.root / ".shortlink-backups"):
            raise LifecycleError("备份父目录必须位于 .shortlink-backups/ 内，避免敏感备份进入 Docker 构建上下文")
        relative = str(base.resolve().relative_to(self.root)) + "/"
        if self.git("check-ignore", "--quiet", "--", relative, check=False).returncode:
            raise LifecycleError("备份目录必须已被 Git 忽略，避免下一次升级误报工作区改动：" + relative)
        base.mkdir(mode=0o700, parents=True, exist_ok=True)
        backup = Path(tempfile.mkdtemp(prefix=datetime.now().strftime("%Y%m%d-%H%M%S-") + old_sha[:8] + "-", dir=base))
        self.backup_path = backup
        for source, name in [(self.env_file, "env"), (self.config_file, "config.yaml"),
                             (self.root / "docker-compose.yml", "docker-compose.yml"), (self.state_file, "state.json")]:
            if source.is_file():
                shutil.copyfile(source, backup / name)
                os.chmod(backup / name, 0o600)
        (backup / "old-sha").write_text(old_sha + "\n")
        (backup / "images.json").write_text(json.dumps(images, indent=2) + "\n")
        mysql = [c for c in containers if (c.get("Config", {}).get("Labels") or {}).get("com.docker.compose.service") == "mysql"]
        if not mysql or not all(c.get("State", {}).get("Running") for c in mysql):
            raise LifecycleError("无法备份 MySQL：请先启动已有 mysql 容器，再执行升级；配置备份位于 " + str(backup))
        print("备份数据库与配置：", backup, flush=True)
        dump = 'exec mysqldump --single-transaction --routines --events --triggers --no-tablespaces -u root --password="$MYSQL_ROOT_PASSWORD" "$MYSQL_DATABASE"'
        command = ["docker", "exec", mysql[0]["Id"], "sh", "-c", dump]
        # Stream through gzip: no database-sized buffer and no password in host argv.
        with tempfile.TemporaryFile() as error_output:
            process = subprocess.Popen(command, cwd=self.root, stdout=subprocess.PIPE, stderr=error_output)
            try:
                with gzip.open(backup / "mysql.sql.gz", "wb") as destination:
                    shutil.copyfileobj(process.stdout, destination)
            finally:
                process.stdout.close()
                status = process.wait()
        if status:
            (backup / "mysql.sql.gz").unlink(missing_ok=True)
            raise LifecycleError("数据库备份失败，未切换代码或重建服务。配置备份位于 " + str(backup))
        return backup

    def wait_ready(self, config, timeout=180):
        deadline = time.monotonic() + timeout
        expected = set(config["services"])
        while True:
            containers = self.inspect_containers()
            running = {c["Config"]["Labels"].get("com.docker.compose.service") for c in containers
                       if c.get("State", {}).get("Running") and c.get("State", {}).get("Health", {}).get("Status", "healthy") == "healthy"}
            if expected <= running:
                app = config["services"].get("app", {})
                port = next((p for p in app.get("ports", []) if p.get("published")), None)
                if port:
                    host = port.get("host_ip", "127.0.0.1")
                    host = "127.0.0.1" if host in ("", "0.0.0.0") else host
                    host = "[::1]" if host == "::" else ("[" + host + "]" if ":" in host else host)
                    try:
                        with urlopen("http://%s:%s/api/config" % (host, port["published"]), timeout=5) as response:
                            if response.status == 200 and isinstance(json.load(response).get("data"), dict):
                                return
                    except (URLError, OSError, ValueError):
                        pass
                else:
                    return
            if time.monotonic() >= deadline:
                raise LifecycleError("服务未通过健康检查；数据卷和备份已保留，请查看 docker compose logs")
            time.sleep(3)

    def update(self, *, branch="main", check_only=False):
        if self.git("rev-parse", "--show-toplevel").stdout.strip() != str(self.root):
            raise LifecycleError("脚本必须位于 Shortlink Git 仓库根目录下")
        if self.git("status", "--porcelain", "--untracked-files=all").stdout.strip():
            raise LifecycleError("工作区存在未提交或未跟踪文件，请先保存修改；不会覆盖本地文件")
        if not self.env_file.is_file():
            raise LifecycleError("缺少 .env；首次安装请运行 bash manage.sh install，不会重新生成旧密钥")
        self.require_docker()
        current_config = self.configuration()
        self.resolve_project(current_config)
        containers = self.inspect_containers()
        old_sha = self.git("rev-parse", "HEAD").stdout.strip()
        self.git("check-ref-format", "--branch", branch)
        print("检查仓库 origin/" + branch, flush=True)
        self.git("fetch", "--prune", "origin", branch, capture=False)
        target = self.git("rev-parse", "FETCH_HEAD").stdout.strip()
        if self.git("merge-base", "--is-ancestor", old_sha, target, check=False).returncode:
            raise LifecycleError("本地与远端已分叉或本地领先，停止升级；不会重置或覆盖提交")
        print("本体：%s -> %s；版本：%s -> %s" % (old_sha[:12], target[:12], self.version(), self.version(target)), flush=True)
        with tempfile.TemporaryDirectory(prefix="shortlink-update-") as temporary:
            prospective = Path(temporary) / "docker-compose.yml"
            prospective.write_text(self.git("show", target + ":docker-compose.yml").stdout)
            config = self.configuration(prospective)
            dockerfile = self.git("show", target + ":Dockerfile").stdout
        runtime, bases = self.image_references(config, dockerfile)
        state = self.state()
        previous = dict(state.get("images", {}))
        images, pulled_changes = {}, set()
        for reference in sorted(runtime | bases):
            before = self.image_id(reference)
            if before:
                previous[reference] = before
            print("检查镜像：" + reference, flush=True)
            self.docker("pull", reference, capture=False)
            images[reference] = self.image_id(reference)
            if not images[reference]:
                raise LifecycleError("拉取后无法读取镜像 ID：" + reference)
            if before != images[reference]:
                pulled_changes.add(reference)
            print("  " + ("已下载新镜像" if before != images[reference] else "已是最新"), flush=True)
        running_by_service = {(c.get("Config", {}).get("Labels") or {}).get("com.docker.compose.service"): c for c in containers}
        runtime_changed = any(running_by_service.get(name, {}).get("Image") != images.get(service.get("image"))
                              for name, service in config["services"].items() if not service.get("build"))
        bases_changed = state.get("build_bases") != {ref: images[ref] for ref in bases}
        source_changed = old_sha != target or state.get("revision") != target
        unhealthy = set(config["services"]) != set(running_by_service) or any(
            not c.get("State", {}).get("Running") or c.get("State", {}).get("Health", {}).get("Status", "healthy") != "healthy" for c in containers)
        needs_build = source_changed or bases_changed
        needs_update = needs_build or runtime_changed or unhealthy or bool(pulled_changes)
        if check_only:
            print("检查完成：" + ("存在待应用更新" if needs_update else "本体和全部配置镜像均为最新") + "；未切换代码、备份或重启服务。")
            return
        if not needs_update:
            print("本体和全部配置镜像均为最新，无需重建或重启。")
            return
        backup = self.backup(old_sha, containers, previous)
        # Persist cleanup inventory before replacing containers, so failed upgrades are removable too.
        old_state = self.state()
        history = set(old_state.get("managed_image_ids", [])) | set(previous.values()) | {c["Image"] for c in containers}
        old_state.update({"root": str(self.root), "project": self.project, "managed_image_ids": sorted(history),
                          "backup_dirs": sorted(set(old_state.get("backup_dirs", [])) | {str(backup)})})
        self.state_file.write_text(json.dumps(old_state))
        os.chmod(self.state_file, 0o600)
        try:
            if old_sha != target:
                self.git("merge", "--ff-only", target, capture=False)
            self.compose("config", "--quiet")
            if needs_build:
                self.compose("build", "--pull", "--build-arg", "APP_VERSION=" + self.version(),
                             "--build-arg", "VCS_REF=" + target,
                             "--build-arg", "SHORTLINK_PROJECT=" + self.project, capture=False)
            self.compose("up", "-d", "--no-build", "--remove-orphans", capture=False)
            self.wait_ready(config)
            self.save_state(config, images, bases)
        except (LifecycleError, OSError) as exc:
            raise LifecycleError("升级未完成：%s\n配置与数据卷未删除。旧提交：%s\n备份：%s\n不要自动降级数据库；恢复前检查迁移兼容性。" % (exc, old_sha, backup)) from exc
        print("升级完成：Shortlink %s；备份：%s" % (self.version(), backup))

    def validate_source_removal(self):
        protected = {Path("/"), Path.home().resolve(), Path("/tmp"), Path("/home"), Path("/media"), Path("/opt"), Path("/usr"), Path("/var"), Path("/srv")}
        if self.root in protected or len(self.root.parts) < 3:
            raise LifecycleError("拒绝删除系统目录或用户主目录")
        required = ["go.mod", "docker-compose.yml", "deploy.sh", "Dockerfile"]
        if not all((self.root / name).is_file() for name in required) or "module shortlink" not in (self.root / "go.mod").read_text():
            raise LifecycleError("安装目录标记不完整，拒绝删除源码")
        if (self.root / ".git").is_file():
            raise LifecycleError("这是共享 Git worktree，不能自动删除；请使用 --keep-source 保留源码目录")
        if (self.root / ".git").is_dir():
            worktrees = self.git("worktree", "list", "--porcelain").stdout
            if sum(line.startswith("worktree ") for line in worktrees.splitlines()) > 1:
                raise LifecycleError("主仓库仍被其他 worktree 使用，请使用 --keep-source 保留共享 Git 数据")

    def validate_local_paths(self):
        for path in (self.env_file, self.config_file):
            if not path.resolve().is_relative_to(self.root):
                raise LifecycleError("配置文件位于安装目录外，拒绝不完整卸载；请先将配置移入项目目录")
        # Never descend into a mount belonging to another filesystem.
        mounts = Path("/proc/self/mountinfo")
        if mounts.exists():
            for line in mounts.read_text().splitlines():
                mount = Path(re.sub(r"\\([0-7]{3})", lambda m: chr(int(m[1], 8)), line.split()[4]))
                if mount.is_relative_to(self.root):
                    raise LifecycleError("安装目录内存在挂载点，请先卸载：" + str(mount))

    def uninstall(self, *, yes=False, keep_source=False):
        self.validate_local_paths()
        if not keep_source:
            self.validate_source_removal()
        self.require_docker()
        config = None
        if self.env_file.is_file():
            try:
                config = self.configuration()
            except LifecycleError:
                print("配置校验失败，将按已记录项目名和 Docker 标签查找资源。")
        self.resolve_project(config)
        state = self.state()
        generated, backup_dirs = [], []
        if keep_source:
            generated = [self.env_file, self.config_file, self.state_file, self.root / ".shortlink-operation.lock",
                         self.root / ".shortlink-backups", self.root / "build", self.root / "server", self.root / "shortlink"]
            generated += list(self.root.glob(".shortlink-upgrade-backup-*"))
            backup_dirs = [Path(path) for path in state.get("backup_dirs", [])]
            generated += backup_dirs
            generated = [Path(os.path.abspath(path)) for path in generated]
            if any(path == self.root or not path.parent.resolve().is_relative_to(self.root) for path in generated):
                raise LifecycleError("拒绝删除安装目录外的生成文件")
        containers = self.inspect_containers()
        volumes = self.labelled_ids("volume")
        networks = self.labelled_ids("network")
        images = set(state.get("managed_image_ids", [])) | {c["Image"] for c in containers}
        if config:
            runtime, bases = self.image_references(config)
            images.update(self.image_id(ref) for ref in runtime | bases)
        elif (self.root / "Dockerfile").is_file():
            images.update(self.image_id(ref) for ref in self.build_images((self.root / "Dockerfile").read_text()))
        images.update(self.docker("image", "ls", "--filter", "label=io.shortlink.project=" + self.project, "-q", "--no-trunc").stdout.split())
        images.discard("")
        print("卸载项目：", self.project)
        print("安装目录：", self.root)
        print("容器 %d；项目数据卷 %d；网络 %d；候选镜像 %d" % (len(containers), len(volumes), len(networks), len(images)))
        print("将永久删除短链、数据库、Redis/Cap 数据、密钥、配置和升级备份。")
        print("源码目录" + ("保留；仅删除生成的配置、备份和构建文件。" if keep_source else "也会一并删除（包括其中的本地文件）。"))
        print("Docker 引擎、其他项目资源、仍被其他容器使用的镜像及共享构建缓存保留。", flush=True)
        if not yes:
            if input("确认请输入 UNINSTALL " + self.project + "：").strip() != "UNINSTALL " + self.project:
                print("已取消，未删除任何资源。")
                return
        if containers:
            self.docker("container", "rm", "--force", "--volumes", *[c["Id"] for c in containers], capture=False)
        for volume in volumes:
            # Docker refuses volumes still used by another container; no --force.
            self.docker("volume", "rm", volume, capture=False)
        for network in networks:
            self.docker("network", "rm", network, capture=False)
        retained = []
        for image in sorted(images):
            if not self.image_id(image):
                continue
            users = self.docker("ps", "-a", "--filter", "ancestor=" + image, "-q").stdout.split()
            if users:
                retained.append(image)
                continue
            # Remove all aliases for this content ID, without ever forcing removal.
            details = json.loads(self.docker("image", "inspect", image).stdout)[0]
            for reference in details.get("RepoTags") or []:
                if reference != "<none>:<none>":
                    self.docker("image", "rm", reference, capture=False)
            if self.image_id(image):
                self.docker("image", "rm", image, capture=False)
        if self.labelled_ids("container") or self.labelled_ids("volume") or self.labelled_ids("network"):
            raise LifecycleError("仍有项目 Docker 资源未删除；保留配置和目录，请排查后重试")
        if keep_source:
            for path in generated:
                if path.is_symlink() or path.is_file():
                    path.unlink()
                elif path.is_dir():
                    shutil.rmtree(path)
            for path in backup_dirs:
                try:
                    path.parent.rmdir()  # Only remove an empty backup parent, never unrelated files.
                except OSError:
                    pass
        else:
            shutil.rmtree(self.root)
        print("卸载完成；本项目容器、数据卷、网络和生成文件已清理。")
        if retained:
            print("因仍被其他容器使用而保留的共享镜像：" + ", ".join(retained))


@contextlib.contextmanager
def operation_lock(root):
    path = root / ".shortlink-operation.lock"
    with path.open("a") as handle:
        os.chmod(path, 0o600)
        try:
            fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError as exc:
            raise LifecycleError("已有升级或卸载操作正在运行，请等待完成") from exc
        yield


def main():
    parser = argparse.ArgumentParser(description="Shortlink 项目生命周期管理（需要 Python 3.9+、Docker Compose v2）")
    actions = parser.add_subparsers(dest="action", required=True)
    actions.add_parser("install", help="运行安装向导")
    update = actions.add_parser("update", help="检查本体和全部配置镜像，备份后按需升级")
    update.add_argument("--check", action="store_true", help="仅 fetch/pull 到本地缓存，不切换代码或重启服务")
    update.add_argument("--branch", default=os.environ.get("SHORTLINK_UPGRADE_BRANCH", "main"))
    update.add_argument("--project", help="显式指定 Compose 项目名（移动过安装目录时先核对资源）")
    uninstall = actions.add_parser("uninstall", help="永久删除本项目 Docker 资源、数据、配置和安装目录")
    uninstall.add_argument("--yes", action="store_true", help="跳过交互确认，自动化调用时使用")
    uninstall.add_argument("--keep-source", action="store_true", help="保留源码，仍删除数据库、密钥、配置和备份")
    uninstall.add_argument("--project", help="显式指定 Compose 项目名")
    actions.add_parser("record", help=argparse.SUPPRESS)
    args = parser.parse_args()
    os.umask(0o077)
    lifecycle = Lifecycle(Path(__file__).resolve().parents[1], getattr(args, "project", None))
    try:
        if args.action == "record":
            lifecycle.record()
        else:
            with operation_lock(lifecycle.root):
                if args.action == "install":
                    lifecycle.run(["bash", str(lifecycle.root / "deploy.sh"), "--install-internal"], capture=False)
                elif args.action == "update":
                    lifecycle.update(branch=args.branch, check_only=args.check)
                else:
                    lifecycle.uninstall(yes=args.yes, keep_source=args.keep_source)
    except (LifecycleError, OSError, ValueError, EOFError) as exc:
        print("操作失败：" + str(exc), file=sys.stderr)
        return 1
    except KeyboardInterrupt:
        print("\n操作已中断，请检查当前服务状态后重试。", file=sys.stderr)
        return 130
    return 0


if __name__ == "__main__":
    if sys.version_info < (3, 9):
        sys.exit("需要 Python 3.9+")
    sys.exit(main())
