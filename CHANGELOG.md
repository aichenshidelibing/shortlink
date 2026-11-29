# 更新记录

<a id="v1-5"></a>

## 1.5 — 2026-11-29

- 新增 `update.sh`：检查仓库代码、全部 Compose 服务镜像及 Dockerfile 基础镜像，按变化执行升级。
- 新增 `uninstall.sh`：确认后清理项目 Docker 资源、数据、配置、备份和安装目录，并保护其他项目及共用资源。
- 新增 `manage.sh`：安装、升级、卸载统一菜单，支持直接指定操作。
- 升级前自动备份配置、MySQL、提交和镜像清单；失败保留数据及诊断信息，升级不删除数据卷。
- 新增部署清单和操作锁；`--check` 支持仅检查并缓存镜像。
- 根目录引入 `VERSION=1.5`，同步后端、后台前端和 Docker 标签；API 增加不可被显示设置覆盖的 `release_version`。
- 兼容 `bash deploy.sh upgrade`；旧默认显示版本在加载时迁移到 1.5。
- 补充生命周期回归测试、版本一致性测试，以及 [操作文档](./docs/OPERATIONS.md)。

完整接口说明见 [API.md](./API.md)。
