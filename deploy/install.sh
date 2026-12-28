#!/bin/bash
# 从已校验的发布目录安装。常规更新不触碰代理进程，只有首次迁移和专门的代理更新需要切换代理。
set -euo pipefail
test "$(id -u)" = 0
dir=/opt/nodehub
units=/etc/systemd/system
mode=${1:-auto}
if [ "$mode" = auto ]; then
  if [ -x "$dir/nodehub-engine" ]; then mode=web; else mode=install; fi
fi

# 哈希资源先上线，入口文件最后原子替换，旧页面仍能读取旧资源。
publish_assets() {
  test -s dist/index.html
  install -d -m 755 "$dir/dist/assets"
  for file in dist/assets/*; do
    test -f "$file"
    dest="$dir/dist/assets/${file##*/}"
    install -m 644 "$file" "$dest.next"
    mv -f "$dest.next" "$dest"
  done
  install -m 644 dist/index.html "$dir/dist/index.next"
  mv -f "$dir/dist/index.next" "$dir/dist/index.html"
}

# 比较文件内容，避免发布相同版本时无谓重启。
publish_service() {
  local name=$1 unit=$2 changed=0 running
  # 此前若只预置了新文件，显式发布代理时仍需比较当前运行的程序。
  running=$(systemctl show -p MainPID --value "$unit" 2>/dev/null || true)
  if [[ "$running" =~ ^[1-9][0-9]*$ ]] && ! test "$dir/$name" -ef "/proc/$running/exe"; then
    changed=1
  fi
  test -s "build/$name"
  test -s "deploy/$unit.service"
  if ! cmp -s "build/$name" "$dir/$name"; then
    install -m 755 "build/$name" "$dir/$name.next"
    mv -f "$dir/$name.next" "$dir/$name"
    changed=1
  fi
  if ! cmp -s "deploy/$unit.service" "$units/$unit.service"; then
    install -m 644 "deploy/$unit.service" "$units/$unit.service"
    systemctl daemon-reload
    changed=1
  fi
  systemctl enable "$unit"
  if [ "$changed" = 1 ]; then systemctl restart "$unit"; else systemctl start "$unit"; fi
  systemctl is-active "$unit"
}

case "$mode" in
  assets)
    publish_assets
    ;;
  web)
    test -x "$dir/nodehub-engine"
    if test -s dist/index.html; then publish_assets; fi
    publish_service nodehub-web nodehub
    ;;
  engine)
    test -x "$dir/nodehub-web"
    publish_service nodehub-engine nodehub-engine
    ;;
  engine-next)
    # 只允许单元兼容的已拆分部署。原子替换路径，当前代理仍持有原可执行文件。
    systemctl is-active --quiet nodehub-engine
    cmp -s deploy/nodehub-engine.service "$units/nodehub-engine.service"
    test -s build/nodehub-engine
    if ! cmp -s build/nodehub-engine "$dir/nodehub-engine"; then
      install -m 755 build/nodehub-engine "$dir/nodehub-engine.next"
      mv -f "$dir/nodehub-engine.next" "$dir/nodehub-engine"
    fi
    ;;
  install)
    test -x /usr/local/bin/verge-sing-box
    test -s build/nodehub-engine
    test -s build/nodehub-web
    test -s deploy/nodehub.service
    test -s deploy/nodehub-engine.service
    if ! id nodehub >/dev/null 2>&1; then
      useradd --system --user-group --home-dir /var/lib/nodehub --shell /usr/sbin/nologin nodehub
    fi
    install -d -m 755 "$dir"
    install -d -m 750 -o root -g nodehub /etc/nodehub
    if [ ! -f /etc/nodehub/admin.env ]; then
      install -m 600 admin.env /etc/nodehub/admin.env
    fi
    . /etc/nodehub/admin.env
    install -m 755 deploy/cert-hook /etc/letsencrypt/renewal-hooks/deploy/nodehub
    if ! test -s /etc/nodehub/site.pem; then
      RENEWED_LINEAGE="/etc/letsencrypt/live/$NODE_IP" /etc/letsencrypt/renewal-hooks/deploy/nodehub
    fi
    if test -s dist/index.html; then publish_assets; else test -s "$dir/dist/index.html"; fi
    # 老版本持有全部监听端口，仅在首次拆分时停止合并进程。
    if systemctl is-active --quiet nodehub && ! test -x "$dir/nodehub-engine"; then
      systemctl stop nodehub
    fi
    publish_service nodehub-engine nodehub-engine
    publish_service nodehub-web nodehub
    ;;
  *)
    echo '用法: bash deploy/install.sh [assets|web|engine|engine-next|install]' >&2
    exit 2
    ;;
esac
