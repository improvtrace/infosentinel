#!/usr/bin/env bash
# InfoSentinel one-step install
#
# Usage:
#   sudo ./install.sh                     install to /usr/local/infosentinel (default)
#   sudo PREFIX=/opt/infosentinel ./install.sh   custom install directory
#   sudo ./install.sh --no-systemd        do not register a systemd service
#
# Unified directory layout:
#   $PREFIX/bin/infosentinel          the binary
#   $PREFIX/config/config.yaml        bootstrap config (database/log/storage/state_dir; business config is managed in the web console)
#   $PREFIX/.tests/                   runtime dependencies and outputs (database, logs, artifact space, dedup state)
#
# Runtime paths are decided by config.yaml (defaults to .tests/..., relative to the working directory;
# systemd uses $PREFIX as the working directory, so to customize them edit config/config.yaml after installing).
set -euo pipefail

PREFIX="${PREFIX:-/usr/local/infosentinel}"
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
# Package layout: <root>/{bin,config,scripts}; this script lives in scripts/, and the package root is one level up
PKG_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
NO_SYSTEMD=0
[ "${1:-}" = "--no-systemd" ] && NO_SYSTEMD=1

if [ "$(id -u)" -ne 0 ]; then
  echo "Error: run the install script as root or with sudo" >&2
  exit 1
fi

echo "==> 安装目录:${PREFIX}"

echo "==> 创建系统用户(infosentinel)与服务目录"
SVC_USER="${SVC_USER:-infosentinel}"
if ! id -u "$SVC_USER" >/dev/null 2>&1; then
  if command -v useradd >/dev/null 2>&1; then
    useradd --system --no-create-home --shell /usr/sbin/nologin "$SVC_USER" 2>/dev/null || true
    echo "    已创建系统用户 $SVC_USER"
  fi
fi

mkdir -p "$PREFIX/bin" "$PREFIX/config" "$PREFIX/.tests/data" "$PREFIX/.tests/data/state" "$PREFIX/.tests/logs" "$PREFIX/.tests/artifacts"

echo "==> 安装二进制"
install -m 0755 "$PKG_ROOT/bin/infosentinel" "$PREFIX/bin/infosentinel"

echo "==> 写入配置(config/config.yaml;已存在则跳过,不会覆盖你的配置)"
if [ ! -f "$PREFIX/config/config.yaml" ]; then
  # 路径由 config.yaml 决定:模板默认 .tests/...(相对工作目录),
  # 需要自定义数据库/日志位置时,安装后直接编辑该文件
  cp "$PKG_ROOT/config/config.example.yaml" "$PREFIX/config/config.yaml"
  echo "    已生成 $PREFIX/config/config.yaml"
else
  echo "    $PREFIX/config/config.yaml 已存在,保持不变"
fi

# 属主:服务以专用用户运行,可写目录归该用户
if id -u "$SVC_USER" >/dev/null 2>&1; then
  chown -R "$SVC_USER:$SVC_USER" "$PREFIX/.tests"
  chown "$SVC_USER:$SVC_USER" "$PREFIX/config" "$PREFIX/config/config.yaml" 2>/dev/null || true
  echo "==> 已设置属主:$SVC_USER"
fi

# systemd 服务
if [ "$NO_SYSTEMD" -eq 0 ] && command -v systemctl >/dev/null 2>&1; then
  echo "==> 注册 systemd 服务(infosentinel.service)"
  sed -e "s|__PREFIX__|${PREFIX}|g" "$SCRIPT_DIR/infosentinel.service" \
    > /etc/systemd/system/infosentinel.service
  systemctl daemon-reload
  systemctl enable infosentinel.service >/dev/null
  echo "    已启用开机自启;启动服务:sudo systemctl start infosentinel"
else
  echo "==> 跳过 systemd(未检测到或使用 --no-systemd)"
  echo "    手动启动:sudo ${PREFIX}/bin/infosentinel -c ${PREFIX}/config/config.yaml serve"
fi

cat <<EOF

安装完成!
  目录:    ${PREFIX}
  启动:    sudo systemctl start infosentinel
  状态:    sudo systemctl status infosentinel
  界面:    http://127.0.0.1:8080(server.addr 可在 Web 界面"全局设置"修改)
  日志:    journalctl -u infosentinel -f  或  ${PREFIX}/.tests/logs/infosentinel.log

下一步:
  1. 按需编辑 ${PREFIX}/config/config.yaml(部署路径,默认 .tests/ 即可)
  2. export INFOSENTINEL_ENCRYPT_KEY=... 并写入 systemd 环境文件(见 ${PREFIX}/config)
  3. 打开管理界面 → 配置 → 全局设置,填写模型 API Key(加密存储),完成主题 / 推送目标 / 任务设置
EOF
