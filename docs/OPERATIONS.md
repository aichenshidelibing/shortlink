# Shortlink 1.5 安装、升级与卸载

[返回 README](../README.md)

## 统一入口

在 Git 克隆的项目目录中执行：

```bash
bash manage.sh
```

选择 `1` 安装、`2` 检查并升级、`3` 完整卸载、`0` 退出。菜单只调用所选脚本，也支持直接指定操作：

```bash
bash manage.sh install       # deploy.sh 安装向导
bash manage.sh update        # update.sh
bash manage.sh uninstall     # uninstall.sh，运行时要求二次确认
bash manage.sh version       # 1.5
```

操作依赖 Bash、Python 3.9+、Git、Docker 和 Docker Compose v2。安装向导还使用 curl、openssl 等原有部署依赖。升级/卸载要求当前账号能够访问 Docker daemon；不会自动提升权限或重新安装 Docker。脚本按自身位置定位项目，在其他工作目录执行绝对路径也可使用。

## 安装

```bash
git clone https://github.com/aichenshidelibing/shortlink.git
cd shortlink
bash manage.sh install
```

按照向导设置管理员密码、端口和通知渠道。安装会初始化 .env、配置、MySQL/Redis/Cap 数据，构建应用并启动。已有数据库时不会重新生成缺失的数据库密码来覆盖旧凭据，应先找回原 .env。

安装完成后自动生成私有部署清单 `.shortlink-state.json`，分别记录上次成功部署的版本、代码提交、应用镜像 ID，以及检查过程中观察到的镜像清理清单。检查或下载镜像不会把运行版本提前标为已更新。该文件、锁文件和备份不进入 Git，也不进入 Docker 构建上下文。

## 更新检查与升级

```bash
bash update.sh --check      # 仅检查
bash update.sh              # 检查后按需升级
# 兼容原入口
bash deploy.sh upgrade
```

### 检查范围

1. 从 `origin/main` fetch 并比较提交；相同提交显示“仓库代码已是最新”，版本号相同但提交变化显示“同版本代码修订”，只有 `VERSION` 变化才显示“发行版本更新”。只允许快进更新，本地有修改、未跟踪文件、分叉或领先提交时停止。
2. 解析目标版本的 Compose 文件，检查 MySQL、Redis、Cap、Cap Valkey 等所有声明的外部服务镜像。
3. 解析目标 Dockerfile 的所有外部 `FROM`，检查 Go 构建镜像和 Alpine 运行基础镜像。应用本体是本地构建产物，通过代码和基础镜像判断是否重建，不会尝试从公共仓库拉取本地应用镜像。
4. 对每个引用执行 `docker pull` 并比较内容 ID，区分首次缓存、内容变化和内容未变；首次下载不等于发现新发行版本。以运行容器的实际镜像 ID 判断服务是否需要切换，以成功部署时记录的基础镜像 ID 判断是否需要重建。
5. 单独核对运行中应用的 OCI 构建提交及发行版本。即使已经手动 `git pull`，磁盘源码已更新，也会识别尚未更新的旧容器；无 OCI 信息时只信任与当前应用镜像 ID 明确绑定的部署记录，无法证明来源则提示“需要核验重建”，不称为新版本。

**检查的是仓库配置的 tag/digest 是否变化**，不会擅自将 MySQL 等依赖切换到不同主版本。更换固定版本标签由仓库代码更新决定。`--check` 会 fetch Git、下载镜像到本地缓存并记录镜像清理清单，但不改变已部署版本记录，不切换工作区代码、不做数据库备份、不重建或重启服务。

<a id="image-pull-retries"></a>

### 镜像超时与重试

每个镜像默认最多尝试 **3 次**，单次超时 **300 秒**；重试前依次等待 **2 秒、4 秒**。一个镜像失败后仍会继续检查后面的镜像，并在最后汇总：

- **有本地缓存**：继续使用缓存，明确标记“未确认远端最新”，不把网络错误当作“已是最新”。如代码或其他镜像有待应用变化，仍会尝试升级。
- **没有本地缓存**：列出所有缺失的必要镜像；全部检查结束后返回失败，不切换代码或服务。解决网络问题后可直接重试。
- **只有首次缓存、没有实际部署差异**：不因此备份或重启；缺少可验证的部署基线时仍需核验构建。

例如 `tiago2/cap:latest` 超时但本地已有该镜像时，仍会检查 `valkey/valkey:9-alpine`，最终报告 Cap 沿用缓存。缓存降级仅覆盖镜像拉取；应用构建中的 Go 依赖下载、Alpine 软件包安装仍可能需要网络。

### 应用更新

存在更新时先执行：

- 校验目标 Compose 配置，保留现有 .env、加密密钥、管理员密码及 Cap 凭据；不会进入安装提问流程。
- 在 `.shortlink-backups/<时间>-<旧提交>-<随机后缀>/` 备份 .env、可选本地配置、Compose 文件、旧部署清单、旧提交及镜像清单。
- 使用正在运行的 MySQL 容器执行逻辑备份，流式压缩为 `mysql.sql.gz`。MySQL 未启动或备份失败时停止，不切换代码或服务。
- 快进更新代码。应用构建提交过旧、来源未知或基础镜像变化时执行 `compose build`，传入发行版本及目标 Git 提交；不重复 `--pull`，避免再次拉取破坏缓存降级。只有外部服务镜像变化时复用已确认的应用镜像。
- 执行 `compose up -d --no-build --pull never --remove-orphans`，由 Compose 更新发生变化的容器；原有不健康容器会强制重建。升级不执行 `down -v`，保留全部数据卷。
- 等待项目服务运行/健康及应用 `/api/config` 返回成功，再核对运行中应用的构建提交、构建镜像 ID 与各外部服务的实际镜像 ID；全部匹配后才记录已部署版本并报告完成。缓存降级时仍会保留远端未确认的警告。

没有更新且服务健康时，不创建备份，不重建，不重启。缺少基础镜像部署基线或无法证明当前应用构建来源的旧安装会保守核验重建。依赖服务重建可能造成短暂中断，并非零停机升级。

备份文件包含敏感凭据，目录权限为仅本人访问，凭据文件为 `600`。请自行将需要长期保留的备份复制到安全位置；完整卸载会删除项目内备份。

### 可选参数

```bash
bash update.sh --branch main
bash update.sh --project shortlink
# 网络较慢时调整单次超时、最多尝试次数及重试等待基数
SHORTLINK_PULL_TIMEOUT=600 SHORTLINK_PULL_RETRIES=5 SHORTLINK_PULL_RETRY_DELAY=3 bash update.sh
```

`SHORTLINK_UPGRADE_BRANCH` 兼容原升级分支配置，默认 `main`。`SHORTLINK_ENV_FILE` / `SHORTLINK_CONFIG_FILE` 可指定原安装使用的文件，**不会 source 执行 .env**。`SHORTLINK_UPGRADE_BACKUP_DIR` 可指定安装目录 .shortlink-backups/ 内、已经被 Git 忽略的子目录，防止敏感备份进入 Docker 构建上下文。

拉取参数为当前进程环境变量：`SHORTLINK_PULL_RETRIES`（1–10，包含首次尝试）、`SHORTLINK_PULL_TIMEOUT`（1–3600 秒，单次上限）、`SHORTLINK_PULL_RETRY_DELAY`（0–60 秒，乘以已失败次数后等待）。不会从 `.env` 执行或自动导入这些参数。

Compose 项目名优先使用实际解析配置；.env 丢失的卸载场景则尝试容器工作目录标签和部署清单。若移动过安装目录，应确认目标资源归属，再显式传 `--project`。

### 升级失败与恢复

必要镜像无缓存且拉取失败、或数据库备份失败时，不切换代码或重启。构建失败时旧容器继续运行；若新容器已启动但健康检查或实际部署核对失败，脚本报错，保留原已部署版本记录、配置、数据卷和备份，不宣称成功，也不会自动回滚数据库。

先检查 `docker compose ps`、`docker compose logs --tail=100`。备份中的 `old-sha`、`images.json` 和 `mysql.sql.gz` 用于人工恢复。代码可以按旧提交取回，数据库若已有不兼容迁移，应按备份和对应数据库版本恢复；不要直接降级正在使用的数据卷。恢复会覆盖数据，应在确认当前数据和备份后操作。

## 完整卸载

```bash
bash uninstall.sh
```

脚本先显示项目名、安装目录和待清理资源数，要求输入 `UNINSTALL <项目名>`。取消不会删除项目资源。自动化已明确确认数据删除时可用：

```bash
bash uninstall.sh --yes
```

**此操作不可恢复，默认连同当前安装目录一起删除。** 清理包括：

- 项目标签对应的全部容器、孤立容器及其匿名卷。
- 经归属标签核实的项目命名数据卷，包括 MySQL 短链数据、Redis、Cap Valkey；项目网络。Compose 声明为 `external` 的卷和网络保留。
- 部署清单记录的现有和历史镜像，以及能识别的项目应用镜像、配置的基础/服务镜像；删除前确认没有其他容器引用，仅移除已识别的项目镜像标签，同一内容的无关别名保留。
- .env、密钥、本地配置、项目内升级备份、构建产物、日志及安装目录中的源码和 Git 元数据。

Docker 资源逐项删除，某一项失败后仍会处理其余资源，最后复查容器、卷及网络并汇总错误。删除或检查出错时返回非零退出码，保留配置、清单和目录，供排查后重试；Docker daemon 异常不会被当成“镜像不存在”。

即使 .env 缺失、配置或清单损坏，也会尝试通过可验证的配置、工作目录标签和部署清单确定资源归属。损坏的 JSON 清单可忽略并给出警告；有效清单指向其他安装目录仍会拒绝。无法证明归属时停止，需要核查后显式指定 `--project`。

以下共享资源不删除：**Docker/Compose 软件、其他项目的容器/卷/网络、external 卷和网络、仍被其他容器引用的镜像、镜像的无关别名、Docker 的共享构建缓存，以及用户自行配置的外部 Nginx、证书、DNS、系统镜像加速设置。** 这些资源不属于 Shortlink 独占安装文件；卸载完成时会列出本次按保护规则保留的资源。脚本不执行全局 `docker system prune` 或 `docker volume prune`。旧版未记录且无法归属的全局缓存也不会猜测删除。

### 仅保留源码

```bash
bash uninstall.sh --keep-source
```

仍永久删除项目数据库、缓存、密钥、配置和默认备份，但保留 Git 源码目录及一个空的 `.shortlink-operation.lock` 文件，使并发操作始终锁住同一 inode。记录的备份删除路径只允许在 `.shortlink-backups/` 内，不能借清单路径删除其他源码目录。共享 Git worktree 必须使用此模式，避免损坏其他工作区的 Git 注册信息。安装目录有挂载点、配置位于目录外或项目名与其他安装目录冲突时，脚本会停止，要求先核实资源归属。

## 版本信息

发行版本由根目录 `VERSION` 标识，当前为 **1.5**，与后端默认版本、后台页面默认值及 Docker OCI 镜像标签保持一致。`/api/config` 和后台 `/{suffix}/api/version` 增加 `release_version` 字段表示真实发行版本；原 `version` 字段保留管理员自定义显示功能。

旧默认值 `BETA2.0-ALPHA` 在加载时归为新默认 `1.5`，已有明确自定义显示版本仍保留。源码升级通过 Git 提交判断，镜像升级通过内容 ID 判断，不依赖用户可修改的显示版本。

本次脚本修正仍属于 **1.5**，发布到 `main` 的新提交；已发布的 `v1.5` 标签保持原样。菜单标题和 `manage.sh version` 表示当前源码目录的发行版本，运行容器的实际版本及构建提交在升级检查中单独显示。获取修正后再执行检查：

```bash
cd ~/shortlink
git pull --ff-only origin main
bash manage.sh update
```
