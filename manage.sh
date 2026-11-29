#!/usr/bin/env bash
set -euo pipefail
SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
VERSION="$(cat "$SCRIPT_DIR/VERSION")"
usage() {
    echo "Shortlink 仓库版本 $VERSION — 安装 / 升级 / 卸载"
    echo "运行容器的实际版本和构建提交会在升级检查时单独核对。"
    echo '用法: bash manage.sh [install|update|uninstall|version] [操作参数]'
    echo '  install                运行安装向导'
    echo '  update [--check]        检查代码及全部镜像，按需备份升级'
    echo '  uninstall [--yes]      永久清理项目资源、数据和安装目录'
    echo '             [--keep-source]  保留源码，仍删除运行数据和密钥'
}
action="${1:-}"
if [ -z "$action" ]; then
    usage
    echo ''
    echo '1) 安装'
    echo '2) 检查并升级'
    echo '3) 完整卸载（删除所有项目数据）'
    echo '0) 退出'
    read -r -p '请选择 [0-3]: ' action || exit 0
else
    shift
fi
case "$action" in
    1|install) exec bash "$SCRIPT_DIR/deploy.sh" install "$@" ;;
    2|update|upgrade) exec bash "$SCRIPT_DIR/update.sh" "$@" ;;
    3|uninstall) exec bash "$SCRIPT_DIR/uninstall.sh" "$@" ;;
    0|exit) exit 0 ;;
    version|--version) printf '%s\n' "$VERSION" ;;
    help|--help|-h) usage ;;
    *) usage >&2; exit 2 ;;
esac
