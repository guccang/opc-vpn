# NodeHub

NodeHub 是部署在单台 Linux 主机上的私人节点分享后台。Vue 3 和 TypeScript 构建前端，Go 服务在 8443 直接提供 HTTPS，SQLite 保存邀请、授权、访客密钥和操作记录。管理地址为 `https://公网IPv4:8443/admin`，无需域名。

## 分发给访客

1. 使用独立管理密码登录，点「创建分享」。为每个人单独建一条记录，备注只对管理员可见。
2. 默认自动识别设备、双节点、10 分钟内兑换一次。可指定设备、单节点、1 到 10080 分钟有效期、1 到 10 次兑换，或设置 6 位提取码。多个兑换名额供同一访客的多个设备使用，共享节点凭据。
3. 在弹窗关闭前复制链接或保存二维码。有提取码时建议另行发送。分享地址中的 `#` 和后面的内容都要保留。网址预览不会扣次数。
4. 对方打开页面并确认兑换，先保存个人订阅地址，再按设备导入。每次兑换另可从页面手动下载一次。关闭后无法找回明文链接，丢失时需在管理页面重置授权。
5. 后台可查看兑换、订阅请求和手动下载记录，列表展示最近 200 条。客户端定时更新也会留下请求记录。

| 操作 | 未使用的分享 | 已兑换订阅 | 已下载配置 |
| --- | --- | --- | --- |
| 邀请过期、次数用完、撤销分享 | 失效 | 有效 | 有效 |
| 重置 | 旧邀请失效，发新邀请 | 旧订阅失效 | 原凭据失效 |
| 停用 | 失效 | 失效 | 原凭据失效 |

个人订阅没有自动到期时间或用量上限，可反复刷新。链接持有人可以复制配置。下载限制仅作用于领取页的文件接口，无法阻止已获授权的人转发订阅或保存配置。若泄露请重置或停用。不同访客的授权相互独立。

## 客户端

- Windows 和 macOS 的 Clash Verge Rev 在「订阅」里粘贴个人订阅地址，导入后启用。
- Android 的 Clash Meta 在「配置」中选「＋」和「从 URL 导入」。若浏览器不能唤起应用，复制地址手动粘贴。
- iOS 的 Shadowrocket 选择 Subscribe 类型，粘贴个人订阅地址。此格式为 Base64 编码的节点链接列表，手动下载为文本，手机端的分流和选择策略由客户端管理。
- Clash 配置依赖客户端的 GeoSite 和 GeoIP 数据。首次导入须保证客户端能取得规则数据。

## 运行边界

- 原有个人代理服务独立运行。NodeHub 不读取原有节点的配置，不占用 443 和 8388。
- 有已激活的访客时，独立 sing-box 子进程按需监听 9443/TCP 与 8389/TCP、UDP。变更有效用户集合会重建访客进程，其他访客可能需短暂重连。最后一份授权取消后关闭访客监听。
- 8443/TCP 使用 Let's Encrypt 公网 IP 证书。Certbot standalone 续期时需要公网 80/TCP 可达。续期钩子将证书和私钥原子替换至 `/etc/nodehub/site.pem`，新 TLS 连接自动加载。检查定时器用 `systemctl list-timers --all | grep certbot`。
- 管理会话 8 小时有效，使用 Secure、HttpOnly、SameSite=Strict Cookie。登录和兑换有限速。站点应保持直连 HTTPS，不要在上游记录订阅请求路径。管理会话在服务重启后失效。
- `/var/lib/nodehub/nodehub.db` 包含敏感节点凭据。请用 SQLite 在线备份或停机备份，并限制访问权限。删除数据库将导致所有访客授权失效。管理密码摘要位于 `/etc/nodehub/admin.env`。只使用高熵随机管理密码。
- 排查服务使用 `systemctl status nodehub` 和 `journalctl -u nodehub`。停止分发服务会同时停止访客线路，原有个人线路继续运行。

## 构建与更新

本项目使用 Go 1.27、Node.js 24、npm，服务端为 Linux amd64。前端产物、发布文件和任何凭据均不提交到仓库。

```sh
# 安装锁定依赖并构建前端
npm ci
npm run build

# 只运行授权生命周期测试
go test -run '^TestInviteLifecycle$' .

# 交叉编译服务端
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o build/nodehub .
```

发布时在受保护的暂存目录放置 `build/nodehub`、`dist/`、`deploy/`。初次部署需要预置支持 Reality 的 `/usr/local/bin/verge-sing-box`、已签发的 IP 证书和暂存目录下权限 0600 的 `admin.env`，其中 NODE_IP 为公网 IPv4，ADMIN_HASH 为随机管理密码的 SHA-256 小写十六进制摘要。更新时沿用现有后台凭据。检查发布包后以 root 在暂存目录执行 `bash deploy/install.sh`。此安装脚本用于专用主机，运行前应检查服务名、账户和端口冲突。
