# Viya

<p align="center"><img src="assets/logo.png" alt="Viya" width="112"></p>

<p align="center"><strong>自托管的 Caddy 可视化管理面板</strong><br>反向代理、静态网站、TLS 证书、动态 DNS 与 TCP/UDP 转发，一个控制台管完。</p>

<p align="center">简体中文 · <a href="README.en.md">English</a></p>

<p align="center"><a href="https://viya.861010.xyz/"><strong>项目官网：viya.861010.xyz</strong></a> — 功能介绍、界面截图与九套主题在线预览</p>

<p align="center">
  <a href="https://github.com/ringer520/viya-proxy/releases/latest"><img alt="Release" src="https://img.shields.io/github/v/release/ringer520/viya-proxy?color=blue"></a>
  <a href="https://hub.docker.com/r/ringer520/viya-proxy"><img alt="Docker" src="https://img.shields.io/badge/docker-ringer520%2Fviya--proxy-2496ed?logo=docker&logoColor=white"></a>
  <a href="LICENSE"><img alt="License" src="https://img.shields.io/badge/license-MIT-green"></a>
</p>

<p align="center"><img src="docs/screenshots/02-overview.webp" alt="Viya 运行概览：资源、流量趋势与待处理异常"></p>

**目录**：[快速开始](#快速开始) · [安全提示](#安全提示) · [功能概览](#功能概览) · [界面预览](#界面预览) · [安装](#安装) · [备份与恢复](#备份与恢复) · [从源码构建](#从源码构建) · [卸载](#卸载)

## 快速开始

```sh
curl -fsSL https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | sh
```

中国大陆服务器如遇 GitHub 网络连接受限，可使用国内加速镜像（建议显式传入 `GH_PROXY` 加速 Release 包下载）：

```sh
curl -fsSL https://ghproxy.net/https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | GH_PROXY=https://ghproxy.net/ sh
# 或备用节点
curl -fsSL https://gh-proxy.com/https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | GH_PROXY=https://gh-proxy.com/ sh
```

安装完成后打开 `http://服务器IP:8181`，首次访问创建管理员账号。支持 systemd Linux 与 OpenWrt，提供 amd64 / arm64 / armv7 版本；Docker 见[安装](#安装)。

> [!IMPORTANT]
> 按本页安装脚本或 Docker 部署后，面板默认监听 `0.0.0.0:8181`（所有网卡），首个管理员可从任何能访问面板的 IP 创建。**在 VPS 或任何公网可达的机器上，先读[安全提示](#安全提示)再初始化。** 直接运行未配置的二进制时默认值不同，只监听 `127.0.0.1:8181`；两种默认值的区别见[安装](#安装)一节。

## 安全提示

Viya 管着域名、证书和全部流量。默认配置偏保守，但有三件事只能由你确认。

### 初始化之前

- **不要把未初始化的面板暴露到公网。** 首次创建管理员不校验来源，谁先打开谁就是管理员。
- **VPS 上安装时就把面板绑到回环**，初始化走 SSH 隧道：

```sh
# 服务器上安装，面板只监听本机
VIYA_INSTALL_LISTEN=127.0.0.1:8181 sh install.sh

# 本地建立隧道后访问 http://127.0.0.1:8181
ssh -L 8181:127.0.0.1:8181 root@你的服务器
```

### 配好 HTTPS 之后

打开 **面板设置 → 访问与安全 → 禁止从公网用 IP 打开面板**。开启后：

| 访问方式 | 结果 |
| --- | --- |
| 反代到面板的域名 | 放行（从站点表自动识别，不用手填） |
| 局域网 IP | 放行 |
| 公网 IP、未登记的域名 | 403，且在登录之前就拒绝 |
| 本机 / SSH 隧道 | 放行，用于误配置后恢复 |

需要更严的控制时，展开同一张卡片里的「高级」：指定允许的域名、来源网段、强制 HTTPS 跳转。

<details>
<summary>防呆机制与恢复方式</summary>

保存时会用你当前这次请求回放新规则。如果新规则会把你锁在外面，保存直接被拒绝并给出提示，而不是保存成功后再也进不来。

真的锁住了，SSH 进去删规则即可：

```sh
python3 -c "
import sqlite3
c = sqlite3.connect('/var/lib/viya/viya.db')
c.execute(\"DELETE FROM panel_settings WHERE key='panel_access'\")
c.commit()"
sudo systemctl restart viya
```

</details>

### 始终要做的

- **主密钥单独保管。** `/etc/viya/secrets/master.key` 决定 DNS 凭据能否解密。它和备份放在一起，等于没有加密。
- **配置导出含业务凭据与证书**，不要公开分享。
- **反代到面板的机器必须写进 `VIYA_TRUSTED_PROXIES`。** 否则所有访客看起来是同一个 IP，登录限流、地区封禁、审计日志会一起失真；勾了「强制 HTTPS」还会 308 循环。

## 功能概览

| 能力 | 说明 |
| --- | --- |
| Web 服务 | 反向代理、静态站点（含在线文件管理、批量删除与 **SPA 单页应用回退**）、URL 重定向；按 HTTP/HTTPS 监听管理，支持路径匹配、**SSE 流式响应**、上游调优（含跳过内网自签 TLS 证书校验）、克隆与启停 |
| TLS 证书 | 申请与自动续期、进度查看、自定义上传；站点可复用匹配的泛域名证书；**内网自签 CA 根证书下载与多平台信任指南** |
| 动态 DNS | A / AAAA / CNAME；跟随网卡或固定地址，定时与手动更新，固定地址失效会报错而非静默替换 |
| DNS 凭据 | **11 家厂商**（Cloudflare、DNSPod、阿里云、华为云、GoDaddy、Namecheap、DigitalOcean、Vultr、DuckDNS、Porkbun、Hetzner）；凭据用独立主密钥加密存储 |
| TCP / UDP 转发 | 单协议或双协议规则，**支持 TCP PROXY Protocol（v1 / v2）**，与 Web 服务分别统计近 30 天连接与流量 |
| 访问安全 | IP/CIDR 封禁（支持**访问日志一键封禁与时长选择**）、访问控制与防自锁校验、登录限流、自动封禁、安全响应头、**配置变更审计**、**作用域受限 API 令牌** |
| 运行维护 | **Caddy 核心独立安装/更新与自动回滚（支持 Docker 持久化与离线包上传升级）**、**面板离线包上传升级**、**9 通道告警通知**（飞书/钉钉/企微/Telegram/Discord/Bark/ntfy/Gotify/Webhook）、**Prometheus `/api/v1/metrics` 指标**、低延迟资源监控、访问日志、程序日志、流量趋势（最长 90 天）、加密配置导出与导入、自动恢复点（保留 5 个）与**恢复前 Diff 对比 / 脱敏 Caddy JSON 预览** |
| 账号与界面 | 多管理员与只读账号、中英文、六套基础主题与三套二次元主题 |

## 界面预览

运行概览展示服务器资源、可切换时间范围的流量趋势和需要关注的服务状态；点击 Web 错误率可按站点和状态码查看异常计数（只保留聚合统计，不保存逐条请求）。

<details>
<summary>展开查看其他界面</summary>

| Web 服务 | TCP / UDP 端口转发 |
| --- | --- |
| ![Web 服务](docs/screenshots/03-proxy-sites.webp) | ![端口转发](docs/screenshots/04-layer4.webp) |

| 动态 DNS | SSL 证书 |
| --- | --- |
| ![动态 DNS](docs/screenshots/05-ddns.webp) | ![SSL 证书](docs/screenshots/06-certificates.webp) |

| DNS 凭据 | IP 封禁 |
| --- | --- |
| ![DNS 凭据](docs/screenshots/07-dns-providers.webp) | ![IP 封禁](docs/screenshots/08-ip-bans.webp) |

| 访问日志 |
| --- |
| ![访问日志](docs/screenshots/09-logs.webp) |

</details>

## 安装

### Linux（systemd）

```sh
curl -fsSL https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | sh
```

中国大陆服务器如遇 GitHub 网络连接受限，可使用国内加速镜像（建议显式传入 `GH_PROXY` 加速 Release 包下载）：

```sh
curl -fsSL https://ghproxy.net/https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | GH_PROXY=https://ghproxy.net/ sh
# 或备用节点
curl -fsSL https://gh-proxy.com/https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | GH_PROXY=https://gh-proxy.com/ sh
```

安装会校验 Release 包的 SHA-256、创建 systemd 服务并设置开机自启。首次安装默认同时安装精简版 Caddy 引擎（约 17 MB），日常面板升级包（约 7 MB）与 Caddy 引擎独立发布。`v0.9.0` 作为过渡版本在压缩包内附带精简版 Caddy 以便旧版（`≤ v0.8.0`）直接网页一键升级；后续常规面板升级仅更新 Viya 主程序，不再重复下载 Caddy。**重跑安装脚本或离线升级时具备不降级保护**：若本机已有更新版本的 Caddy 核心会自动保留，不会被旧包覆盖。Caddy 核心的缺失安装、独立更新与修复统一在面板右上角 **「引擎正常」** 状态按钮中操作（仅重启 Caddy 进程，面板保持在线；新核心启动失败时自动回滚）。需要 `curl` 或 `wget`、`tar`、`python3`（3.6+）与系统 CA 证书，安装器会尝试用系统包管理器补齐；下载前会先各取 256 KiB 实测速度、按快慢排序选源；默认取消低速熔断，仅在连续 45 秒完全无数据（0 B/s）时切换镜像，中途断流优先原地断点续传。普通用户可执行同一命令，安装器会通过 `sudo` 重新运行。

<details>
<summary>端口冲突、防火墙与版本固定</summary>

检测到默认端口被占用时会提示选择新端口，也可显式指定：

```sh
curl -fsSL https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | VIYA_INSTALL_LISTEN=0.0.0.0:8182 sh
```

启用了系统防火墙时，需允许局域网访问面板 TCP 端口，以及 Web 服务端口（通常 80/443）。

固定版本安装：

```sh
curl -fsSL https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | VERSION=v1.0.0 sh
```

也可按需覆盖 Caddy 引擎版本或跳过引擎下载（已有可用 `/opt/viya/bin/caddy` 时）：

```sh
curl -fsSL https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | SKIP_CADDY_DOWNLOAD=1 sh
# 或单独下载/修复 Caddy 引擎
sudo /opt/viya/bin/viya install-caddy
```

环境变量必须放在管道右侧。

</details>

<details>
<summary>服务管理与自更新</summary>

```sh
sudo systemctl status viya.service
sudo journalctl -u viya.service -f
sudo systemctl restart viya.service
```

systemd 安装可在「面板设置」中检查并执行 Viya 面板自更新（仅替换主程序，不重复下载 Caddy）；Caddy 核心可在右上角 **「引擎正常」** 状态按钮中独立检查更新、安装或修复，也可在终端运行 `sudo /opt/viya/bin/viya install-caddy`。Docker 环境的面板升级通过拉取新镜像完成，但 Caddy 核心支持直接从右上角状态按钮更新。

**只运行一个面板实例。** `VIYA_LISTEN` 的默认值取决于部署方式：直接运行未配置的二进制是 `127.0.0.1:8181`（仅本机）；systemd 安装脚本与 Docker 镜像都设为 `0.0.0.0:8181`（所有网卡），如需收窄可在安装时指定 `VIYA_INSTALL_LISTEN=<局域网IP>:8181`。v0.6.3 起，绑定到具体局域网 IP 时**同一个进程**会额外监听 `127.0.0.1:<端口>`（IPv6 可用时还有 `[::1]`）：本机健康检查、自反代站点与局域网访问指向同一套账号和站点，同时不会把面板暴露到其它网卡。`0.0.0.0` 和回环绑定本身已覆盖本机，不会重复创建监听。

```sh
ss -lntp | grep 8181                                    # 可能有多行，但必须都属于同一个 viya.service 进程
sudo journalctl -u viya.service | grep 'Viya API listening'   # 启动日志含 addresses / data_dir / version / pid
/opt/viya/bin/viya version                              # 只打印版本并退出，不会启动服务
```

如果出现不同 PID 的第二个监听，说明仍有独立实例，`sudo kill <PID>` 即可。Viya 对同一数据目录加实例锁，重复启动会被拒绝并打印具体目录；启动时若发现同端口已被其它地址占用也会告警。不带环境变量直接执行二进制时，其默认回环地址已被主服务占用，会直接启动失败，不会再悄悄生成第二套面板。

**自动重启只在有服务管理器时执行。** 改监听端口、自更新与端口回滚需要先确认进程退出后会被拉起（systemd 系统单元或 OpenWrt procd）。容器、SSH 会话里手工启动的进程不会被主动关闭：改端口会返回明确错误，自更新仍安装新二进制但提示手动重启，避免面板从网页上把自己关到再也起不来。

</details>

### Docker

数据库、证书、网站文件、Caddy 数据、日志与主密钥统一放在容器内 `/var/lib/viya`，建议只映射一个宿主机目录。仓库根目录的 [`docker-compose.yml`](docker-compose.yml) 就是下面这份配置，也可以直接下载后 `docker compose up -d`。

```sh
sudo mkdir -p /opt/viya/data && cd /opt/viya
```

```yaml
services:
  viya:
    image: ringer520/viya-proxy:latest
    container_name: viya
    restart: unless-stopped
    ports:
      - "8181:8181"       # 面板
      - "80:80"           # HTTP 网站及 HTTP-01 验证
      - "443:443"         # HTTPS 网站
      - "443:443/udp"     # HTTP/3（可选）
    volumes:
      - /opt/viya/data:/var/lib/viya
```

```sh
docker compose up -d
docker compose logs -f viya
```

访问 `http://服务器IP:8181`。面板升级用 `docker compose pull && docker compose up -d`。Caddy 核心也可直接在面板右上角 **「引擎正常」** 状态按钮中独立更新（或在容器内执行 `docker exec viya /opt/viya/bin/viya install-caddy`），更新文件持久化保存在 `/var/lib/viya/bin/caddy`（重建容器后保留）；如果以后拉取的新镜像内置了更新版本的 Caddy，将自动优先使用镜像版本。

<details>
<summary>端口冲突、证书验证与更新注意</summary>

- 面板端口冲突时改宿主机侧映射，例如 `18181:8181`。
- 宿主机的 80/443 被占用需先解决，且网站实际监听端口要与映射一致。
- HTTP-01 验证要求域名的 80 端口对公网可达，否则改用 DNS-01。
- 更新前备份 `/opt/viya/data`，并保留其中 `master.key`，否则已有 DNS 凭据无法解密。
- **不要用 `docker compose down -v` 更新**，它会删除数据卷。

</details>

### OpenWrt

支持使用 procd 的 **amd64、arm64、armv7**，不支持 MIPS。SSH 登录路由器后以 root 执行：

```sh
wget -qO- https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | sh
```

中国大陆网络可使用镜像加速：

```sh
wget -qO- https://ghproxy.net/https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | sh
```

通用入口会识别 OpenWrt 并调用专用安装器。新安装默认访问 `http://路由器IP:8181`，数据在 `/opt/viya/data`，主密钥在 `/etc/viya/secrets/master.key`。

<details>
<summary>80 端口冲突（LuCI 占用）与高级参数</summary>

OpenWrt 的 80 端口默认由 LuCI 的 uhttpd 占用，而 Viya 的 Web 监听默认是 80/443。安装器会指出占用进程并继续安装，但在释放端口或改监听之前，**已保存的站点无法对外服务**，表现为配置应用失败。两种处理方式：

```sh
# 让 LuCI 让出 80（之后 LuCI 在 8080）
uci set uhttpd.main.listen_http='0.0.0.0:8080' '[::]:8080'
uci commit uhttpd && /etc/init.d/uhttpd restart

# 或保持 LuCI 不动，在面板「Web 服务 → 监听端口」把 80/443 改到其他端口
```

指定版本与端口：

```sh
wget -O /tmp/viya-install.sh https://raw.githubusercontent.com/ringer520/viya-proxy/main/deploy/install-openwrt.sh
VERSION=v1.0.0 VIYA_INSTALL_PORT=8181 sh /tmp/viya-install.sh
```

需要 `curl` 或 `wget`、`tar`、`sha256sum`、`netstat`、UCI 与 HTTPS CA 证书（opkg 系安装 `ca-bundle`，apk 系安装 `ca-certificates`）。`/opt` 必须是持久化目录或已挂载的外部存储，日常面板升级需 `/tmp` 约 48 MiB 可用空间，首次下载 Caddy 引擎需约 96 MiB。安装器不会自动开放 WAN 端口。小内存路由器建议挂外部存储或改用独立 Linux 主机。

OpenWrt 安装器支持离线解压包直接安装（`sh viya-linux-<arch>/deploy/openwrt/install.sh`）、Caddy 核心不降级保护以及 IPv6 监听地址健康探测（`[::1]`）。脚本已在 BusyBox ash 环境下完成模拟验证，但尚未做全型号真机验证，需在实际设备确认固件、CPU、存储与网络兼容性。升级前复制数据、密钥与程序到 `/opt/viya/backups/install-*`。

</details>

### 手动更新

除了在面板 **「面板设置 → 版本与更新」** 中一键自更新外，也可以按部署方式手动升级（所有方式都会保留现有数据库、证书、网站文件与主密钥）：

**Linux（systemd）**

1. **方式一：重跑安装脚本（推荐）**——脚本会自动停止服务、备份当前数据库与二进制并就地升级，失败时自动回滚（`v0.9.0` 为兼容过渡版，旧版 `≤ v0.8.0` 亦可直接在网页「面板设置 → 版本与更新」中一键升级；升至 `v0.9.0` 后，自 `v0.10.0` 起网页升级仅下载约 7 MB 面板包）：

```sh
curl -fsSL https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | sh
# 中国大陆服务器可使用镜像加速
curl -fsSL https://ghproxy.net/https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | GH_PROXY=https://ghproxy.net/ sh
```

2. **方式二：离线 / 手动下载压缩包升级**——从 [Releases](https://github.com/ringer520/viya-proxy/releases) 下载对应架构的面板安装包（`viya-linux-amd64.tar.gz`、`arm64` 或 `armv7`）和 `sha256sums.txt`，校验后执行内置安装脚本（机器上已有 `/opt/viya/bin/caddy` 时会直接复用；全新离线机器需同时从对应 `caddy-v*` 引擎 Release 下载 `viya-caddy-linux-<arch>.tar.gz` 并将 `caddy-linux-<arch>` 放进 `viya-linux-<arch>/bin/`）：

```sh
sha256sum -c sha256sums.txt --ignore-missing
tar -xzf viya-linux-amd64.tar.gz
sudo sh viya-linux-amd64/deploy/install-debian.sh
```

> 若仅需手动替换主程序二进制（不改动 systemd 单元、脚本与已有 Caddy 引擎）：
> ```sh
> sudo systemctl stop viya.service
> sudo install -m 755 viya-linux-amd64/bin/viya-linux-amd64 /opt/viya/bin/viya
> # 如需同步更新 Caddy 引擎，可执行：sudo /opt/viya/bin/viya install-caddy
> sudo systemctl start viya.service
> ```

**Docker**

```sh
docker compose pull && docker compose up -d
```

**OpenWrt**

重新执行安装命令（或解压对应架构压缩包后运行 `sh viya-linux-<arch>/deploy/openwrt/install.sh`）：

```sh
wget -qO- https://ghproxy.net/https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | GH_PROXY=https://ghproxy.net/ sh
```

## 备份与恢复

备份工具位于 `/opt/viya/scripts/`，需要 Python 3.6 或更新版本（只用标准库，无需额外依赖）。安装与升级脚本会自动保留最近 3 份安装器备份（`/var/backups/viya/installer-*`、OpenWrt 为 `/opt/viya/backups/install-*`），更早的会自动清理。

```sh
sh /opt/viya/scripts/backup-linux.sh
```

备份包含一致性 SQLite 副本、托管网站文件、证书与运行数据，默认**不含**主密钥、访问日志与 `data/bin/`（持久化的 Caddy 引擎二进制），保持备份包精简且跨架构通用。产物在 `/var/backups/viya/`，含文件清单、SHA-256 与主密钥指纹。

<details>
<summary>完整迁移、校验、恢复与保留策略</summary>

完整迁移建议短暂停止服务并包含主密钥，脚本结束后自动恢复原先运行的服务（以 root 运行，普通用户加 `sudo`）：

```sh
VIYA_BACKUP_INCLUDE_KEY=1 VIYA_BACKUP_STOP_SERVICE=1 sh /opt/viya/scripts/backup-linux.sh
```

完整备份含账户、凭据与私钥，未额外加密，权限 `0600`，应复制到受保护的离机位置。数据目录之外的网站根目录需另行备份。

校验与恢复演练（不修改现有安装）：

```sh
sh /opt/viya/scripts/restore-linux.sh --verify /path/to/viya-backup.tar.gz
VIYA_RESTORE_KEY=1 sh /opt/viya/scripts/restore-linux.sh --dry-run /path/to/viya-backup.tar.gz
```

正式恢复完整备份时显式允许使用包内密钥；恢复普通备份则省略 `VIYA_RESTORE_KEY=1` 并提供原主密钥：

```sh
VIYA_RESTORE_KEY=1 sh /opt/viya/scripts/restore-linux.sh /path/to/viya-backup.tar.gz
```

恢复会先备份当前数据，验证后替换，并检查 Viya 与 Caddy 就绪状态；启动失败会回退数据和密钥。目标机应先安装 Viya 并使用相同数据目录，可用 `VIYA_DATA_DIR`、`VIYA_MASTER_KEY_FILE`、`VIYA_BACKUP_DIR` 指定路径。

</details>

## 从源码构建

需要 Go 1.27+、Node.js 22 和 pnpm 9。前端会嵌入二进制，运行时不需要 Node.js 或外部数据库。

```sh
pnpm --dir web install --frozen-lockfile
pnpm --dir web build
go build ./cmd/viya
```

前端产物输出到 `internal/web/dist/`，该目录由构建生成、不入库。请务必先执行 `pnpm --dir web build`，否则 `go build` 会因 `go:embed` 找不到文件而失败。Caddy 引擎可通过 `./viya install-caddy` 自动下载，或在 `build/caddy/` 下使用 `-tags "nobadger,nomysql,nopgx,nobbolt"` 独立编译。

改动后建议跑一遍：

```sh
go test ./...
VIYA_E2E_CADDY_BIN=/opt/viya/bin/caddy go test -race ./cmd/viya   # 含真实 Caddy 数据面与安全矩阵 E2E
pnpm --dir web test        # vitest，覆盖按页加载与部分保存重试
python3 -m unittest discover -s scripts -p "test_*.py"
python3 scripts/check_i18n.py
```

此外可使用零依赖的 `scripts/soak_test.py` 对运行中的实例执行并发压测并输出 `p50 / p95 / p99` 延迟统计。前三项均在 CI 的 `checks` 工作流里运行，漏翻的中文文案或未同步的英文词条会让构建失败。

推送 `v*` 标签会触发 GitHub Actions，构建 amd64 / arm64 / armv7 面板安装包、SHA-256 文件与多架构 Docker 镜像（版本说明取自 `docs/releases/<tag>.md`）；推送 `caddy-v*` 标签会独立构建并发布精简版 Caddy 引擎包。

## 卸载

```sh
sudo systemctl disable --now viya.service
sudo rm -f /etc/systemd/system/viya.service
sudo rm -rf /etc/systemd/system/viya.service.d /opt/viya
sudo systemctl daemon-reload
```

以上保留数据库、证书、网站文件与主密钥。确认不再需要数据后，再单独删除 `/var/lib/viya`、`/etc/viya`、`/var/log/viya` 和 `/var/backups/viya`。Docker 执行 `docker compose down`，持久数据仍在 `/opt/viya/data`。

## 协议

Viya 使用 [MIT License](LICENSE)。
