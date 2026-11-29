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
        self.pull_retries = 3
        self.pull_retry_delay = 2
        self.pull_timeout = 300
        self.last_image_checks = {}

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

    def state(self, *, tolerate_corrupt=False):
        if not self.state_file.exists():
            return {}
        try:
            value = json.loads(self.state_file.read_text())
        except (ValueError, OSError):
            value = None
        if not isinstance(value, dict) or not isinstance(value.get("root"), str) or not value.get("root"):
            if tolerate_corrupt:
                print("警告：部署清单损坏，将仅使用已核实的配置及 Docker 归属标签清理。", flush=True)
                return {}
            raise LifecycleError("部署状态文件损坏，请核查 .shortlink-state.json")
        if value["root"] != str(self.root) and not (self.explicit_project and value.get("project") == self.project):
            raise LifecycleError("部署状态文件属于其他安装目录，请核查 .shortlink-state.json")
        if self.project and value.get("project") and value["project"] != self.project:
            raise LifecycleError("部署清单项目名与当前项目不一致，停止操作")
        return value

    def write_state(self, value):
        descriptor, name = tempfile.mkstemp(prefix=".shortlink-state-", suffix=".tmp", dir=self.root)
        temporary = Path(name)
        try:
            with os.fdopen(descriptor, "w") as handle:
                json.dump(value, handle, indent=2)
                handle.write("\n")
            temporary.replace(self.state_file)
        finally:
            temporary.unlink(missing_ok=True)

    @staticmethod
    def normalized_ref(reference):
        for prefix in ("docker.io/library/", "index.docker.io/library/", "docker.io/", "index.docker.io/"):
            if reference.startswith(prefix):
                reference = reference[len(prefix):]
                break
        if "@" not in reference and ":" not in reference.rsplit("/", 1)[-1]:
            reference += ":latest"
        return reference

    @staticmethod
    def image_ids(values):
        if not isinstance(values, list):
            return set()
        return {value for value in values if isinstance(value, str) and re.fullmatch(r"sha256:[a-fA-F0-9]{64}", value)}

    def remember_images(self, images, extra_ids=()):
        """Record cleanup inventory without changing the last deployed revision/version."""
        old = self.state()
        ids = self.image_ids(old.get("managed_image_ids", []))
        ids.update(self.image_ids(list(extra_ids) + list(images.values())))
        refs = old.get("managed_image_refs", {})
        refs = dict(refs) if isinstance(refs, dict) else {}
        refs.update({self.normalized_ref(ref): image for ref, image in images.items() if image})
        old.update({"schema": 2, "root": str(self.root), "project": self.project,
                    "managed_image_ids": sorted(ids), "managed_image_refs": refs})
        self.write_state(old)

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

    def resolve_project(self, config=None, recorded_state=None):
        name = self.project or (config or {}).get("name")
        if not name:
            names = self.docker("ps", "-a", "--filter",
                                "label=com.docker.compose.project.working_dir=" + str(self.root),
                                "--format", '{{.Label "com.docker.compose.project"}}').stdout.split()
            names = sorted(set(names))
            if len(names) > 1:
                raise LifecycleError("此目录对应多个 Compose 项目，请使用 --project 指定")
            name = names[0] if names else (self.state() if recorded_state is None else recorded_state).get("project")
        name = name or os.environ.get("COMPOSE_PROJECT_NAME") or re.sub(r"[^a-z0-9_-]", "", self.root.name.lower())
        if not name or not re.fullmatch(r"[a-z0-9][a-z0-9_-]*", name):
            raise LifecycleError("无法确定合法的 Compose 项目名，请使用 --project 指定")
        if recorded_state and recorded_state.get("project") and recorded_state["project"] != name:
            raise LifecycleError("部署清单项目名与当前配置不一致，停止操作")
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

    def image_id(self, reference, *, strict=False):
        result = self.docker("image", "inspect", "--format", "{{.Id}}", reference, check=False)
        if result.returncode == 0 and result.stdout.strip():
            return result.stdout.strip()
        if strict and not re.search(r"no such (?:image|object):", result.stderr or "", re.I):
            raise LifecycleError("无法核实镜像 %s（Docker 检查退出码 %s），请检查 daemon 后重试" % (reference, result.returncode))
        return ""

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

    @staticmethod
    def external_resources(config, kind, project):
        names = set()
        for key, definition in (config or {}).get(kind, {}).items():
            if isinstance(definition, dict) and definition.get("external"):
                external = definition["external"]
                name = external.get("name") if isinstance(external, dict) else None
                names.add(definition.get("name") or name or key)
        return names

    def save_state(self, config, images, bases):
        containers = self.inspect_containers()
        observed = dict(images)
        app_ids = {}
        for container in containers:
            labels = container.get("Config", {}).get("Labels") or {}
            service = labels.get("com.docker.compose.service")
            if config["services"].get(service, {}).get("build"):
                app_ids[service] = container["Image"]
            reference = container.get("Config", {}).get("Image")
            if reference:
                observed[reference] = container["Image"]
        self.remember_images(observed, [item["Image"] for item in containers])
        state = self.state()
        state.update({"version": self.version(), "revision": self.git("rev-parse", "HEAD").stdout.strip(),
                      "images": images, "build_bases": {ref: images[ref] for ref in bases},
                      "app_image_ids": app_ids, "image_checks": self.last_image_checks,
                      "external_volumes": sorted(set(state.get("external_volumes", [])) | self.external_resources(config, "volumes", self.project)),
                      "external_networks": sorted(set(state.get("external_networks", [])) | self.external_resources(config, "networks", self.project)),
                      "updated_at": datetime.now(timezone.utc).isoformat()})
        self.write_state(state)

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

    def configure_pulls(self):
        for attribute, name, minimum, maximum in [
            ("pull_retries", "SHORTLINK_PULL_RETRIES", 1, 10),
            ("pull_retry_delay", "SHORTLINK_PULL_RETRY_DELAY", 0, 60),
            ("pull_timeout", "SHORTLINK_PULL_TIMEOUT", 1, 3600),
        ]:
            try:
                value = int(os.environ[name]) if name in os.environ else getattr(self, attribute)
                if not minimum <= value <= maximum:
                    raise ValueError()
            except (ValueError, TypeError):
                raise LifecycleError("%s 必须为 %s–%s 的整数" % (name, minimum, maximum)) from None
            setattr(self, attribute, value)

    def pull_image(self, reference):
        before = self.image_id(reference)
        if before:
            self.remember_images({reference: before})
        error = ""
        for attempt in range(1, self.pull_retries + 1):
            print("检查镜像：%s（%d/%d）" % (reference, attempt, self.pull_retries), flush=True)
            try:
                self.docker("pull", reference, capture=False, timeout=self.pull_timeout)
                image = self.image_id(reference)
                if not image:
                    raise LifecycleError("拉取后无法读取镜像 ID")
                self.remember_images({reference: image})
                status = "first_cached" if not before else ("changed" if before != image else "unchanged")
                messages = {"first_cached": "首次缓存下载完成（不是发现新发行版本）", "changed": "本地镜像内容有变化", "unchanged": "远端检查通过，本地镜像内容未变化"}
                print("  " + messages[status], flush=True)
                return {"id": image, "before": before, "status": status, "verified": True}
            except (LifecycleError, OSError, subprocess.TimeoutExpired) as exc:
                error = "拉取超时" if isinstance(exc, subprocess.TimeoutExpired) else str(exc)
                print("  警告：%s；%s" % (reference, error), flush=True)
                if attempt < self.pull_retries:
                    delay = self.pull_retry_delay * attempt
                    print("  %s 秒后重试，之后仍会检查其他镜像。" % delay, flush=True)
                    time.sleep(delay)
        image = self.image_id(reference)
        if image:
            self.remember_images({reference: image})
            print("  继续使用本地缓存；未确认远端最新状态：" + reference, flush=True)
        else:
            print("  无可用本地缓存；记录为阻塞项，继续检查其余镜像：" + reference, flush=True)
        return {"id": image, "before": before, "status": "cached_unverified" if image else "missing", "verified": False, "error": error}

    @staticmethod
    def revision_matches(revision, target):
        return isinstance(revision, str) and bool(re.fullmatch(r"[a-fA-F0-9]{7,64}", revision)) and target.lower().startswith(revision.lower())

    def deployed_app(self, name, container, state):
        if not container:
            return "", ""
        labels = container.get("Config", {}).get("Labels") or {}
        revision = labels.get("org.opencontainers.image.revision", "")
        release = labels.get("org.opencontainers.image.version", "")
        if not re.fullmatch(r"[a-fA-F0-9]{7,64}", revision or ""):
            image = container.get("Image")
            ids = state.get("app_image_ids", {})
            expected = ids.get(name) if isinstance(ids, dict) else None
            revision = state.get("revision", "") if expected and expected == image else ""
            if not release and revision:
                release = state.get("version", "")
        return revision, release

    def verify_deployment(self, config, images, target, app_images, state):
        """Health alone does not prove that Compose switched to the selected build/images."""
        containers = self.inspect_containers()
        for name, service in config["services"].items():
            deployed = [container for container in containers
                        if (container.get("Config", {}).get("Labels") or {}).get("com.docker.compose.service") == name]
            if not deployed:
                raise LifecycleError("升级后缺少服务容器：" + name)
            for container in deployed:
                if service.get("build"):
                    revision, _ = self.deployed_app(name, container, state)
                    if container.get("Image") != app_images.get(name) or not self.revision_matches(revision, target):
                        raise LifecycleError("服务 %s 的实际构建或镜像与目标不符，未记录为部署成功" % name)
                elif container.get("Image") != images.get(service.get("image")):
                    raise LifecycleError("服务 %s 的实际镜像与选定镜像不符，未记录为部署成功" % name)

    def update(self, *, branch="main", check_only=False):
        self.configure_pulls()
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
        state = self.state()
        old_sha = self.git("rev-parse", "HEAD").stdout.strip()
        self.git("check-ref-format", "--branch", branch)
        print("检查仓库 origin/" + branch, flush=True)
        self.git("fetch", "--prune", "origin", branch, capture=False)
        target = self.git("rev-parse", "FETCH_HEAD").stdout.strip()
        if self.git("merge-base", "--is-ancestor", old_sha, target, check=False).returncode:
            raise LifecycleError("本地与远端已分叉或本地领先，停止升级；不会重置或覆盖提交")
        release, target_release = self.version(), self.version(target)
        source_changed = old_sha != target
        if not source_changed:
            print("仓库代码已是最新：%s（仓库发行版本 %s）" % (old_sha[:12], release), flush=True)
        elif release == target_release:
            print("发现同版本代码修订：%s -> %s；发行版本号相同，仍为 %s。" % (old_sha[:12], target[:12], release), flush=True)
        else:
            print("发现发行版本更新：%s -> %s；代码 %s -> %s" % (release, target_release, old_sha[:12], target[:12]), flush=True)
        with tempfile.TemporaryDirectory(prefix="shortlink-update-") as temporary:
            prospective = Path(temporary) / "docker-compose.yml"
            prospective.write_text(self.git("show", target + ":docker-compose.yml").stdout)
            config = self.configuration(prospective)
            dockerfile = self.git("show", target + ":Dockerfile").stdout
        runtime, bases = self.image_references(config, dockerfile)
        running_by_service = {(c.get("Config", {}).get("Labels") or {}).get("com.docker.compose.service"): c for c in containers}
        app_outdated = False
        for name, service in config["services"].items():
            if not service.get("build"):
                continue
            container = running_by_service.get(name)
            revision, running_release = self.deployed_app(name, container, state)
            print("运行中 %s：发行版本 %s，构建提交 %s" % (name, running_release or "未知", revision[:12] or "未知"), flush=True)
            if not self.revision_matches(revision, target):
                app_outdated = True
                print("  " + ("运行中的构建待更新，不能仅按磁盘版本判断。" if revision else "构建来源未知，需要首次核验重建，不代表发现新版本。"), flush=True)
            reference = (container or {}).get("Config", {}).get("Image")
            if reference and self.image_id(reference) != container.get("Image"):
                app_outdated = True
                print("  本地应用标签与运行镜像不一致，需要核验重建。", flush=True)
        previous = dict(state.get("images", {}))
        images, checks = {}, {}
        for reference in sorted(runtime | bases):
            result = self.pull_image(reference)
            checks[reference] = result
            if result["before"]:
                previous[reference] = result["before"]
            if result["id"]:
                images[reference] = result["id"]
        self.last_image_checks = checks
        warnings = [ref for ref, result in checks.items() if not result["verified"]]
        missing = [ref for ref, result in checks.items() if not result["id"]]
        if warnings:
            print("镜像检查汇总：%d 项远端未确认：%s" % (len(warnings), ", ".join(warnings)), flush=True)
        if missing:
            details = [ref + ": " + checks[ref].get("error", "无缓存") for ref in missing]
            raise LifecycleError("全部镜像已检查；以下必要镜像拉取失败且无本地缓存，未切换代码或服务：\n" + "\n".join(details))
        runtime_changed = any(running_by_service.get(name, {}).get("Image") != images.get(service.get("image"))
                              for name, service in config["services"].items() if not service.get("build"))
        bases_changed = state.get("build_bases") != {ref: images[ref] for ref in bases}
        if bases_changed and bases:
            print("基础镜像与上次部署不同或缺少部署基线，需要核验构建。", flush=True)
        unhealthy_names = [name for name in config["services"] if name not in running_by_service or
                           not running_by_service[name].get("State", {}).get("Running") or
                           running_by_service[name].get("State", {}).get("Health", {}).get("Status", "healthy") != "healthy"]
        needs_build = app_outdated or bases_changed
        needs_update = source_changed or needs_build or runtime_changed or bool(unhealthy_names)
        if check_only:
            print("检查完成：%s；未切换代码、备份或重启服务。" % ("存在待应用更新或核验" if needs_update else "当前部署无需更新"), flush=True)
            if warnings:
                print("部分镜像仅有缓存，无法确认全部为远端最新。", flush=True)
            return
        if not needs_update:
            print("当前代码与运行部署一致，无需重建或重启。", flush=True)
            if warnings:
                print("部分镜像使用缓存，未确认远端最新状态。", flush=True)
            else:
                print("全部配置镜像均已完成远端验证。", flush=True)
            return
        backup = self.backup(old_sha, containers, previous)
        self.remember_images(previous, [c["Image"] for c in containers])
        old_state = self.state()
        old_state["backup_dirs"] = sorted(set(old_state.get("backup_dirs", [])) | {str(backup)})
        self.write_state(old_state)
        try:
            if source_changed:
                self.git("merge", "--ff-only", target, capture=False)
            self.compose("config", "--quiet")
            app_images = {name: running_by_service.get(name, {}).get("Image")
                          for name, service in config["services"].items() if service.get("build")}
            if needs_build:
                # Images were already checked; a second --pull would defeat the cached fallback.
                self.compose("build", "--build-arg", "APP_VERSION=" + self.version(),
                             "--build-arg", "VCS_REF=" + target,
                             "--build-arg", "SHORTLINK_PROJECT=" + self.project, capture=False)
                for name, service in config["services"].items():
                    if service.get("build"):
                        reference = self.normalized_ref(service.get("image") or self.project + "-" + name)
                        image = self.image_id(reference, strict=True)
                        if not image:
                            raise LifecycleError("构建后缺少本地应用镜像：" + reference)
                        app_images[name] = image
                self.remember_images({}, app_images.values())
            self.compose("up", "-d", "--no-build", "--pull", "never", "--remove-orphans", capture=False)
            existing_unhealthy = [name for name in unhealthy_names if name in running_by_service]
            if existing_unhealthy:
                self.compose("up", "-d", "--no-build", "--pull", "never", "--force-recreate", "--no-deps", *existing_unhealthy, capture=False)
            self.wait_ready(config)
            self.verify_deployment(config, images, target, app_images, state)
            self.save_state(config, images, bases)
        except (LifecycleError, OSError) as exc:
            raise LifecycleError("升级未完成：%s\n配置与数据卷未删除。旧提交：%s\n备份：%s\n不要自动降级数据库；恢复前检查迁移兼容性。" % (exc, old_sha, backup)) from exc
        print("部署更新完成：Shortlink %s；构建提交 %s；备份：%s" % (self.version(), target[:12], backup), flush=True)
        if warnings:
            print("警告：部分镜像沿用本地缓存，远端最新状态仍未确认：" + ", ".join(warnings), flush=True)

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
                print("配置校验失败，将按已记录项目名和 Docker 标签查找资源。", flush=True)
        state = self.state(tolerate_corrupt=True)
        self.resolve_project(config, recorded_state=state)
        containers = self.inspect_containers()
        exact_directory = any((c.get("Config", {}).get("Labels") or {}).get("com.docker.compose.project.working_dir") == str(self.root) for c in containers)
        if config is None and not state and not exact_directory and not self.explicit_project:
            raise LifecycleError("无法证明资源归属；请核对后用 --project 显式指定，未删除任何资源")
        generated, backup_dirs = [], []
        if keep_source:
            # Keep the lock inode while the source directory survives; unlinking it breaks flock.
            generated = [self.env_file, self.config_file, self.state_file,
                         self.root / ".shortlink-backups", self.root / "build"]
            for name in ("server", "shortlink"):
                candidate = self.root / name
                if candidate.is_file() or candidate.is_symlink():
                    generated.append(candidate)
            generated += list(self.root.glob(".shortlink-upgrade-backup-*"))
            recorded_backups = state.get("backup_dirs", [])
            if not isinstance(recorded_backups, list):
                raise LifecycleError("备份路径清单无效，未执行删除")
            for value in recorded_backups:
                if not isinstance(value, str):
                    raise LifecycleError("备份路径清单无效，未执行删除")
                path = Path(os.path.abspath(value))
                if not path.resolve().is_relative_to(self.root / ".shortlink-backups"):
                    raise LifecycleError("备份清理路径必须位于 .shortlink-backups/ 内，拒绝删除源码目录")
                backup_dirs.append(path)
            generated += backup_dirs
            generated = [Path(os.path.abspath(path)) for path in generated]
            if any(path == self.root or not path.parent.resolve().is_relative_to(self.root) for path in generated):
                raise LifecycleError("拒绝删除安装目录外的生成文件")

        errors, retained = [], []

        def attempt(label, operation):
            try:
                return operation()
            except (LifecycleError, OSError, ValueError, KeyError) as exc:
                message = label + ": " + str(exc)
                errors.append(message)
                print("警告：" + message + "；继续清理其他资源。", flush=True)
                return None

        excluded = {}
        candidates = {}

        def resource_details(kind, identity):
            details = json.loads(self.docker(kind, "inspect", identity).stdout)
            if not isinstance(details, list) or len(details) != 1 or not isinstance(details[0], dict):
                raise LifecycleError("Docker 返回的资源检查结果无效")
            return details[0]

        for kind, field in (("volume", "volumes"), ("network", "networks")):
            protected = self.external_resources(config, field, self.project)
            prior = state.get("external_" + field, [])
            if isinstance(prior, list):
                protected.update(value for value in prior if isinstance(value, str))
            excluded[kind], candidates[kind] = set(), []
            for identity in self.labelled_ids(kind):
                resource = attempt("核实 %s %s" % (kind, identity), lambda k=kind, i=identity: resource_details(k, i))
                if resource is None:
                    excluded[kind].add(identity)
                    continue
                if resource.get("Name", identity) in protected or identity in protected:
                    excluded[kind].add(identity)
                    retained.append(kind + "（external）: " + resource.get("Name", identity))
                elif (resource.get("Labels") or {}).get("com.docker.compose.project") != self.project:
                    excluded[kind].add(identity)
                    retained.append(kind + "（归属不匹配）: " + identity)
                else:
                    candidates[kind].append(identity)

        images = self.image_ids(state.get("managed_image_ids", [])) | {c["Image"] for c in containers}
        owned_refs = {}
        recorded_refs = state.get("managed_image_refs", {})
        if isinstance(recorded_refs, dict):
            for reference, image in recorded_refs.items():
                if isinstance(reference, str) and isinstance(image, str) and image in self.image_ids([image]):
                    owned_refs[self.normalized_ref(reference)] = image
        references = set()
        if config:
            runtime, bases = self.image_references(config)
            references.update(runtime | bases)
            for name, service in config["services"].items():
                if service.get("build"):
                    references.add(service.get("image") or self.project + "-" + name)
                    references.add(self.project + "_" + name)  # Compose v1 compatibility.
        elif (self.root / "Dockerfile").is_file():
            references.update(self.build_images((self.root / "Dockerfile").read_text()))
        for container in containers:
            reference = container.get("Config", {}).get("Image")
            if reference:
                references.add(reference)
        for reference in references:
            image = attempt("核实镜像 " + reference, lambda r=reference: self.image_id(r, strict=True))
            if image:
                images.add(image)
                owned_refs[self.normalized_ref(reference)] = image
        images.update(self.docker("image", "ls", "--filter", "label=io.shortlink.project=" + self.project, "-q", "--no-trunc").stdout.split())
        images.discard("")
        print("卸载项目：", self.project)
        print("安装目录：", self.root)
        print("容器 %d；项目数据卷 %d；网络 %d；候选镜像 %d" % (len(containers), len(candidates["volume"]), len(candidates["network"]), len(images)))
        print("将永久删除项目数据、密钥、配置和升级备份。")
        print("源码目录" + ("保留；保留一个空锁文件以继续防止并发。" if keep_source else "也会一并删除（包括其中的本地文件）。"))
        print("external 资源、无关镜像标签、其他项目资源和共享构建缓存保留。", flush=True)
        if not yes and input("确认请输入 UNINSTALL " + self.project + "：").strip() != "UNINSTALL " + self.project:
            print("已取消，未删除任何资源。")
            return
        for container in containers:
            identity = container["Id"]
            attempt("删除容器 " + identity, lambda i=identity: self.docker("container", "rm", "--force", "--volumes", i, capture=False))
        for kind in ("volume", "network"):
            for identity in candidates[kind]:
                attempt("删除 %s %s" % (kind, identity), lambda k=kind, i=identity: self.docker(k, "rm", i, capture=False))

        def remove_image(image):
            if not self.image_id(image, strict=True):
                return
            users = self.docker("ps", "-a", "--filter", "ancestor=" + image, "-q").stdout.split()
            if users:
                retained.append("镜像（其他容器仍在使用）: " + image)
                return
            details = json.loads(self.docker("image", "inspect", image).stdout)[0]
            tags = [tag for tag in details.get("RepoTags") or [] if tag != "<none>:<none>"]
            unrelated = [tag for tag in tags if owned_refs.get(self.normalized_ref(tag)) != image]
            for reference in tags:
                if reference not in unrelated:
                    attempt("删除项目镜像标签 " + reference, lambda r=reference: self.docker("image", "rm", r, capture=False))
            if unrelated:
                retained.append("镜像无关别名: " + ", ".join(unrelated))
                return
            if self.image_id(image, strict=True):
                self.docker("image", "rm", image, capture=False)

        for image in sorted(images):
            attempt("清理镜像 " + image, lambda i=image: remove_image(i))
        for kind in ("container", "volume", "network"):
            remaining = attempt("复查 " + kind, lambda k=kind: self.labelled_ids(k))
            if remaining:
                remaining = sorted(set(remaining) - excluded.get(kind, set()))
                if remaining:
                    errors.append("残留 %s: %s" % (kind, ", ".join(remaining)))
        if errors:
            raise LifecycleError("卸载未完成，已继续处理其他资源；保留配置、清单和目录以便重试：\n" + "\n".join(errors))
        if keep_source:
            for path in generated:
                if path.is_symlink() or path.is_file():
                    path.unlink()
                elif path.is_dir():
                    shutil.rmtree(path)
            for path in backup_dirs:
                try:
                    if path.parent != self.root:
                        path.parent.rmdir()
                except OSError:
                    pass
        else:
            shutil.rmtree(self.root)
        print("卸载完成；可归属本项目的资源和生成文件已清理。")
        if retained:
            print("按保护规则保留：\n" + "\n".join(retained))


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
