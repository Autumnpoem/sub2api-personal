# Sub2API Personal · 个人账号池

让指定用户在 [Sub2API](https://github.com/Wei-Shaw/sub2api) 里管理自己的 OpenAI 账号和 API Key。管理员按邮箱开通，每个人默认只用自己的账号池，也可以单独获准使用公共池。

[下载 Linux 安装包](https://github.com/Autumnpoem/sub2api-personal/releases/latest) · [安装](#安装) · [权限说明](#权限说明) · [升级与卸载](#升级与卸载) · [MIT + NO CLAUDE](LICENSE)

这是一个独立部署的社区扩展。它在原站侧边栏添加入口，复用同域登录，保留原来的 `/v1` 地址。无需修改 Sub2API 源码、数据库结构或后台保存的菜单配置。

| 身份 | 侧边栏入口 | 可以做什么 |
| --- | --- | --- |
| 管理员 | 我的账户 → 账号池授权 | 查找已有用户，预览将受影响的 Key，开通、编辑公共池或撤销授权 |
| 已授权用户 | 个人账号池 | 通过 OpenAI 网页授权或自己的 Codex `auth.json` 添加账号，查看配额，暂停账号，创建和删除 Key |
| 其他用户 | 无 | 保留原站原有权限，直接访问扩展也会被拒绝 |

![个人账号池中的账号配额与密钥列表](docs/user.png)

<details>
<summary>查看管理员授权页面和公共池选择</summary>

![管理员按邮箱管理授权](docs/admin.png)
![预览已有密钥的影响并选择公共池](docs/grant.png)

</details>

截图由本地模拟服务生成，使用虚构用户和密钥。侧边栏嵌入时沿用主站导航，独立页面保留自己的页头。

## 安装

适用于 Linux + systemd。已在 Ubuntu 22.04 x86_64 和 [Sub2API v0.2.32](https://github.com/Wei-Shaw/sub2api/releases/tag/v0.2.32) 标准模式验证主要流程。ARM64 提供交叉编译包。运行时无需安装 Go、Node.js 或额外数据库。

### 1. 准备主站

- 主站在同一台机器提供回环 HTTP 服务，示例使用 `127.0.0.1:8080`。站点从域名根路径提供服务，公网入口使用 HTTPS。
- 需要 Bash、curl、coreutils、iproute2、util-linux 和支持 `LoadCredential` 的 systemd。升级已有站点前，请备份原站数据。
- 确认主站支持独占组、限制公共组和按组调度。关闭无分组调度，检查没有其他服务占用 `/self/`、`/api/v1/pages/sub2-personal` 或自定义菜单 ID `sub2-personal`。
- 创建具备用户、分组和账号管理权限的 Sub2API 管理 Key。将它写入只有服务管理员可读的文件，格式为单独一行 `ADMIN_API_KEY=实际值`。请勿将密钥写在命令行或提交到仓库。

```bash
sudo install -d -m 0700 /etc/sub2-personal
sudoedit /etc/sub2-personal/admin.env
sudo chmod 0600 /etc/sub2-personal/admin.env
```

### 2. 下载发行包

根据 CPU 架构选择 `amd64` 或 `arm64`。GitHub 自动生成的 Source code 压缩包只包含源码，需自行构建。

```bash
set -e
version=1.0.2
arch=amd64
base="https://github.com/Autumnpoem/sub2api-personal/releases/download/v${version}"
pkg="sub2-personal-${version}-linux-${arch}"
curl -fSLO "$base/$pkg.tar.gz"
curl -fSLO "$base/SHA256SUMS.txt"
sha256sum --check --ignore-missing SHA256SUMS.txt
tar -xzf "$pkg.tar.gz"
cd "$pkg"
sha256sum --check SHA256SUMS
```

### 3. 选择入口方式

**已有反向代理时，推荐只分流网页和扩展路径。** 用下面的命令安装本机服务，替换示例域名和端口。多个入口用英文逗号连接，非标准 HTTPS 端口也需写入 `--origins`。

```bash
sudo ./install.sh --origins https://sub2.example.org \
  --credential /etc/sub2-personal/admin.env \
  --upstream-port 8080 --port 15937
```

首次安装后，在已有反向代理中保留原始 `Host` 和端口，按下表转发。脚本不编辑已有代理的配置。

| 请求 | 示例上游 |
| --- | --- |
| 主站前端 HTML，包括 `/`、`/login`、控制台及 `/custom/*` 页面 | `127.0.0.1:15937` |
| `GET /api/v1/settings/public`、`/api/v1/pages/sub2-personal`、`/self` 和 `/self/*` | `127.0.0.1:15937` |
| `/v1/*`、其他模型接口、其余 API 和静态文件 | 保持原有上游，例如 `127.0.0.1:8080` |

也可以将整个站点交给 `127.0.0.1:15937`，扩展会转发其他请求。此时整个站点依赖扩展服务，外层代理需正确处理客户端 IP、WebSocket 和流式响应。

<details>
<summary>同机穿透进程有专用系统用户时，自动接入原端口</summary>

当穿透程序以专用非 root 用户连接原站的 IPv4 回环端口时，可以由安装器管理路由。需要 nftables 及支持 [SIGUSR1 重载](https://caddyserver.com/docs/command-line#signals) 的 Caddy，已验证 Caddy 2.11.8。

```bash
sudo ./install.sh \
  --origins https://one.example.org:8443,https://two.example.org \
  --credential /etc/sub2-personal/admin.env \
  --upstream-port 8080 --port 15937 \
  --tunnel-user tunneluser --caddy /usr/bin/caddy
```

独立的 nftables 表 `ip sub2_personal` 只匹配该用户发往原回环地址和端口的新 TCP 连接。请勿指定与主站或其他无关服务共用的系统用户。无需调整原穿透目标。入口 Caddy 直接把模型请求交给主站，扩展进程停止时网页可回到原站。卸载时自动撤销专用路由。

</details>

### 可选配置 · 穿透入口记录真实公网 IP

当日志出现 `10.x.x.x` 或 `127.0.0.1` 时，先确认穿透节点传给本机的 `X-Forwarded-For`（XFF）里有没有客户端公网地址。[Caddy 默认忽略上游发来的 XFF](https://caddyserver.com/docs/caddyfile/directives/reverse_proxy#defaults)。从 v1.0.2 起，可以在专用穿透模式中按需启用 `--tunnel-xff`。

**启用条件**：同一入口下的每条隧道都要用已核实的连接来源覆盖 XFF，或将它追加在完整请求头列表最右端。公网域名使用 HTTPS 不能证明本地隧道满足这个条件。请先核对[穿透服务的真实 IP 传递方式](https://doc.natfrp.com/bestpractice/realip.html)。如果节点只透传用户提交的头，或没有提供可信的来源地址，请保持默认关闭。

首次安装时，在穿透安装命令末尾追加 `--tunnel-xff`。已安装穿透模式的用户可进入新发行包目录运行以下命令。

```bash
sudo ./install.sh --tunnel-xff
curl -fsS -D - -o /dev/null https://sub2.example.org/self/healthz
```

返回头 `X-Sub2-Personal-IP-Mode: strict-xff` 表示配置已加载。请分别从每个域名请求一次 `/v1/models`，将主站日志的 `client_ip` 与访问该节点时的真实出口比对。未带 Key 的请求应继续返回 401。公司网络或 VPN 下记录的是穿透节点看到的公网出口，多名用户可能共用同一个地址。

- 启用后，nftables 将本地入口端口限制给指定穿透用户。直接从其他本机进程访问这个端口会被拒绝。Caddy 仅对本机穿透链路使用[从右向左的解析规则](https://caddyserver.com/docs/caddyfile/options#trusted-proxies-strict)，向主站传递单一来源地址，覆盖或清除冲突的 IP 头。
- 该变化可能影响 Key 的 IP 白名单或黑名单。请按 [Sub2API 客户端 IP 说明](https://github.com/Wei-Shaw/sub2api/blob/v0.2.32/deploy/EDGE_SECURITY.md#trusted-client-ips) 检查主站的信任设置和自定义 IP 头。自定义头可能优先于内置头，须在可信入口单独清理。历史用量记录不会重写。
- 普通反代模式由已有网关核验客户端地址，建议保持模型接口的原有上游。此开关仅适用于托管穿透模式。后续升级会保留选项，运行 `sudo ./install.sh --no-tunnel-xff` 可恢复默认行为。

### 4. 检查入口

```bash
python3 verify.py https://sub2.example.org
```

检查脚本不需要管理员凭据，不发起模型推理。刷新主站并登录，从侧边栏打开 `/custom/sub2-personal`。同一域名无需再次登录，不同域名分别使用各自的登录态。原来的独立入口 `/self/` 仍可使用。

## 权限说明

1. 管理员点击「授权用户」，输入现有用户的完整邮箱。确认前，先看已有分组和受影响的 Key 数量。
2. 默认只授权专属 OpenAI 组。若用户原有的公共 Key 还要继续使用，勾选「允许使用公共池」和对应分组。将来新增的公共组不会自动开放。
3. 用户进入「个人账号池」添加自己的上游账号，再选择可用分组创建 Key。扩展只在创建时展示一次完整密钥，列表只显示尾号。客户端继续使用原站 `/v1`。
4. 「编辑公共池」移除某个组后，绑定该组的旧 Key 停止调用。「撤销」会清空该成员可用的标准组。两种操作都保留已有 Key 记录，重新授权后它们可能恢复使用。

**授权会通过官方 API 替换该用户的标准分组权限。** 用户密码、余额和角色保持不变。个人标准组沿用站内余额计费，建组倍率为 1。已持有有效订阅的用户需要先核对订阅权限。不要再把独占组授予其他用户，或给需要隔离的成员另行开放订阅和分组。

## 部署边界

- **登录** 只在网页及公开设置的响应副本中加入[自定义菜单](https://github.com/Wei-Shaw/sub2api/blob/v0.2.32/frontend/src/components/layout/AppSidebar.vue#L749-L785)。[同源页面](https://github.com/Wei-Shaw/sub2api/blob/v0.2.32/frontend/src/views/user/CustomPageView.vue#L293-L319)通过请求头复用主站登录令牌，嵌入地址中不附带令牌。服务端重新核对身份、角色、授权和分组。
- **数据** 原站保存上游账号与 Key，主站和主机管理员仍有相应管理能力。扩展保存用户 ID、邮箱、组权限及账号归属，不把上游密钥写入授权文件。只在可信主站导入自己的登录文件，不要在 Issue 中粘贴授权回调、令牌或凭据。
- **备份** 系统服务目录为 `/opt/sub2-personal`，授权文件为 `/var/lib/sub2-personal/members.json`。请与主站数据一起备份，恢复时保留用户和分组 ID 的对应关系。

## 升级与卸载

在新发行包目录运行以下命令，安装器复用原配置。升级失败时会尝试恢复先前版本。更换端口、穿透用户、Caddy 路径或入口模式时先卸载再安装。

```bash
sudo ./install.sh
python3 verify.py https://sub2.example.org
systemctl status sub2-personal
```

Sub2API 常规升级不会覆盖独立扩展。若官方调整登录、菜单或分组接口，扩展可能需要适配。升级后用测试用户复查授权、建 Key 和撤销公共池权限。

手工配置了反向代理的站点，请先切回原站上游。穿透模式由卸载脚本恢复路由。

```bash
sudo /opt/sub2-personal/uninstall.sh
```

卸载保留授权文件、管理凭据及原站已有的分组、账号和 Key。**卸载不会停用已发出的 Key**，需要停止调用时请先撤销对应权限。

## 从源码构建和测试

Go 版本见 [go.mod](go.mod)。核心程序只依赖标准库。离线测试使用本地模拟服务，无需真实账号。

```bash
go test .
go vet .
go build -o s2portal .
python3 check_portal.py ./s2portal
python3 release.py --arch amd64
python3 release.py --arch arm64
```

可选的浏览器测试需要 Node.js、Playwright 和 Chromium。若使用系统 Chrome，可通过 `BROWSER_BIN` 指定可执行文件。

```bash
python3 check_portal.py ./s2portal --ui
```

在 Linux 上可用 `python3 test_tunnel.py --caddy /usr/bin/caddy` 运行本地回环测试。测试使用虚构地址，覆盖默认模式、IPv4、IPv6、重复请求头、缺失请求头及非受信来源，无需管理员权限或真实穿透节点。

也可在发行包目录内通过用户级 systemd 验证本机回环入口。用户级服务的授权文件默认在 `~/.local/state/sub2-personal/members.json`。

```bash
./install.sh --user --origins http://127.0.0.1:25937 \
  --credential "$HOME/.config/sub2api-admin-api-key" --upstream-port 8080 --port 25937
python3 verify.py http://127.0.0.1:25937
./uninstall.sh --user
```

## 许可证

本项目采用 [MIT + NO CLAUDE License（MITNC-1.0）](LICENSE)，自定义 SPDX 标识为 `LicenseRef-MITNC-1.0`。该许可排除 Anthropic 及条款所定义的相关方，属于源码公开许可，不符合 [OSI 开源定义第 5 条](https://opensource.org/osd)。具体适用范围以仓库中的许可证原文为准。

[许可证模板](https://github.com/the-shop/mitnc) · [Go 运行时和标准库许可](LICENSE-Go) · [Sub2API 上游项目](https://github.com/Wei-Shaw/sub2api)
