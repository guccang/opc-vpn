#!/bin/bash
# 从已校验的发布目录安装，本脚本不会重启原有代理服务。
set -euo pipefail
test "$(id -u)" = 0
test -x /usr/local/bin/verge-sing-box
if ! id nodehub >/dev/null 2>&1; then
 useradd --system --user-group --home-dir /var/lib/nodehub --shell /usr/sbin/nologin nodehub
fi
install -d -m 755 /opt/nodehub /opt/nodehub/dist /opt/nodehub/dist/assets
install -d -m 750 -o root -g nodehub /etc/nodehub
if [ ! -f /etc/nodehub/admin.env ]; then
 install -m 600 admin.env /etc/nodehub/admin.env
fi
. /etc/nodehub/admin.env
install -m 755 deploy/cert-hook /etc/letsencrypt/renewal-hooks/deploy/nodehub
RENEWED_LINEAGE="/etc/letsencrypt/live/$NODE_IP" /etc/letsencrypt/renewal-hooks/deploy/nodehub
install -m 755 build/nodehub /opt/nodehub/nodehub.next
mv -f /opt/nodehub/nodehub.next /opt/nodehub/nodehub
install -m 644 dist/assets/* /opt/nodehub/dist/assets/
install -m 644 dist/index.html /opt/nodehub/dist/index.html
install -m 644 deploy/nodehub.service /etc/systemd/system/nodehub.service
systemctl daemon-reload
systemctl enable nodehub
systemctl restart nodehub
sleep 2
systemctl is-active nodehub
