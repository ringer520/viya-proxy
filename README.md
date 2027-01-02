# Viya

<p align="center"><img src="assets/logo.png" alt="Viya" width="112"></p>

<p align="center">
  <strong>轻量、自托管的 Caddy 可视化管理控制台</strong><br>
  反向代理、静态站点、TLS 证书与内网 CA、动态 DNS、TCP/UDP 四层转发与安全审计，一页管全。
</p>

<p align="center">简体中文 · <a href="README.en.md">English</a></p>

<p align="center">
  <a href="https://viya.861010.xyz/"><strong>项目官网：viya.861010.xyz</strong></a> — 功能介绍、界面截图与九套主题在线预览
</p>

<p align="center">
  <a href="https://github.com/ringer520/viya-proxy/releases/latest"><img alt="GitHub Release" src="https://img.shields.io/github/v/release/ringer520/viya-proxy?color=2563eb"></a>
  <a href="https://hub.docker.com/r/ringer520/viya-proxy"><img alt="Docker Hub" src="https://img.shields.io/badge/docker-ringer520%2Fviya--proxy-2496ed?logo=docker&logoColor=white"></a>
  <img alt="Platforms" src="https://img.shields.io/badge/platforms-amd64%20%7C%20arm64%20%7C%20armv7-10b981">
  <a href="LICENSE"><img alt="License" src="https://img.shields.io/badge/license-MIT-green"></a>
</p>

<p align="center"><img src="docs/screenshots/02-overview.webp" alt="Viya 运行概览：服务器资源、流量趋势与服务状态"></p>

<p align="center">
  <a href="#核心亮点">核心亮点</a> ·
  <a href="#功能全景">功能全景</a> ·
  <a href="#界面预览">界面预览</a> ·
  <a href="#快速安装">快速安装</a> ·
  <a href="#升级与核心管理">升级与核心管理</a> ·
  <a href="#安全最佳实践">安全最佳实践</a> ·
  <a href="#自动化与监控集成">自动化与监控</a> ·
  <a href="#备份与恢复">备份与恢复</a> ·
  <a href="#从源码构建">源码构建</a>
</p>

---

## 核心亮点

- **单二进制、零运行时依赖**：Go 控制平面 + 内嵌 Vue 3 前端 + 单个 SQLite 数据库，无需 Node.js 或外部数据库；日常面板包仅约 **9–10 MB**，精简版 Caddy 引擎（约 **17 MB**）独立发布、按需升级。
- **七层与四层一站管理**：统一管理反向代理、静态网站（在线文件管理 + SPA 回退）、URL 重定向、ACME 自动证书、内网自签 CA 根证书、动态 DNS（**11 家厂商**）与 TCP/UDP 端口转发（支持 **PROXY Protocol v1/v2**）。
- **生产级防呆与可观测性**：面板访问控制保存前自动回放防自锁；每次应用自动留存恢复点（保留最近 5 个日期），支持**回滚前结构化 Diff 对比**与**脱敏 Caddy JSON 生效配置预览**；内置 **9 种告警渠道**、**作用域受限 API 令牌**与 **Prometheus `/api/v1/metrics`**。
- **弱网与离线环境友好**：安装器与在线更新器自动测速选源，默认不因低速中断并支持原地断点续传；同时支持在网页内直接上传 `.tar.gz` 或裸二进制离线升级面板与 Caddy 核心。
- **轻量跨平台**：原生支持 **systemd Linux**、**多架构 Docker** 与 **OpenWrt（procd）**，均提供 `amd64 / arm64 / armv7` 预编译产物。

## 功能全景

| 模块 | 核心能力 |
| --- | --- |
| **Web 服务与反代** | 按 HTTP / HTTPS 监听管理反向代理、静态站点（含在线文件管理、批量删除、**SPA 单页回退**）与 URL 重定向；支持路径匹配/重写、**SSE 流式响应**、上游调优（含跳过内网自签 TLS 校验）、维护模式、克隆与启停 |
| **TLS 证书与内网 CA** | ACME（HTTP-01 / DNS-01）自动申请与续期、实时进度追踪、泛域名复用、自定义 PEM 证书上传；支持**内网自签 CA 根证书下载**（仅输出公钥 `.crt`）与 Windows / macOS / Linux / iOS 信任指引 |
| **DNS 凭据与 DDNS** | 内置 **11 家 DNS 厂商**（Cloudflare、腾讯云 DNSPod、阿里云、华为云、GoDaddy、Namecheap、DigitalOcean、Vultr、DuckDNS、Porkbun、Hetzner），独立主密钥 AES-256-GCM 加密存储；支持 A / AAAA / CNAME 动态解析、跟随网卡或固定地址校验 |
| **TCP / UDP 转发** | 单协议或双协议四层端口转发，支持 **TCP PROXY Protocol（v1 / v2）** 透传真实来源 IP；独立统计近 30 天连接数与流量并查看转发日志 |
| **访问安全与审计** | IP / CIDR 封禁（支持**访问日志一键封禁与 1h / 24h / 7d / 30d / 永久时长预设**）、中国大陆地区访问限制、自动封禁（Fail2Ban-Lite）、三层安全响应头继承、防自锁校验、登录审计、配置变更审计与**作用域受限 API 令牌** |
| **告警、观测与运维** | **9 种告警渠道**（飞书 / 钉钉 / 企业微信 / Telegram / Discord / Bark / ntfy / Gotify / Webhook，按事件过滤 + 证书到期与登录封禁巡检）、**Prometheus `/api/v1/metrics`**、实时资源监控、最长 90 天流量趋势、恢复点 **Diff 对比**与**脱敏生效 Caddy JSON 预览**、加密导出/导入、**面板与 Caddy 核心在线/离线升级与自动回滚** |
| **账号与界面** | 多管理员与只读角色、简体中文 / English 双语、6 套基础主题 + 3 套二次元主题、简洁与紧凑显示模式 |

## 界面预览

运行概览集中展示服务器资源、可切换时间范围的流量趋势及待处理异常；点击 Web 错误率可按站点与状态码查看聚合异常计数（仅保存聚合统计，不留存逐条明文请求）。

<details>
<summary>展开查看其他模块截图</summary>

| Web 服务 | TCP / UDP 端口转发 |
| --- | --- |
| ![Web 服务](docs/screenshots/03-proxy-sites.webp) | ![端口转发](docs/screenshots/04-layer4.webp) |

| 动态 DNS | SSL 证书与内网 CA |
| --- | --- |
| ![动态 DNS](docs/screenshots/05-ddns.webp) | ![SSL 证书](docs/screenshots/06-certificates.webp) |

| DNS 凭据（11 家厂商） | IP 封禁 |
| --- | --- |
| ![DNS 凭据](docs/screenshots/07-dns-providers.webp) | ![IP 封禁](docs/screenshots/08-ip-bans.webp) |

| 访问日志与审计 |
| --- |
| ![访问日志](docs/screenshots/09-logs.webp) |

</details>

## 快速安装

> [!IMPORTANT]
> 通过安装脚本或 Docker 部署后，面板默认监听 `0.0.0.0:8181`，首个管理员可在初始化前从任意可达地址创建。**公网 VPS 部署请先阅读[安全最佳实践](#安全最佳实践)**，建议绑定回环地址后通过 SSH 隧道完成初始化。直接运行未配置的裸二进制时仅默认监听 `127.0.0.1:8181`。

### Linux（systemd）

**标准安装（海外网络）：**

```sh
curl -fsSL https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | sh
```

**中国大陆加速镜像：**

```sh
curl -fsSL https://ghproxy.net/https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | GH_PROXY=https://ghproxy.net/ sh
# 备用节点
curl -fsSL https://gh-proxy.com/https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | GH_PROXY=https://gh-proxy.com/ sh
```

安装完成后打开 `http://服务器IP:8181` 创建初始管理员账号。安装器会自动校验 SHA-256、安装精简版 Caddy 引擎并注册 systemd 服务；下载前对候选镜像各采样 `256 KiB` 测速选优，默认不触发低速熔断（仅在连续 45 秒 `0 B/s` 卡死时切换镜像，断流优先原地续传），普通用户执行会自动通过 `sudo` 提权。

<details>
<summary>高级安装参数、端口冲突、服务管理与单实例说明</summary>

**自定义监听地址 / 固定版本 / 跳过 Caddy 下载**（环境变量需放在管道右侧）：

```sh
# 仅监听本机（公网 VPS 推荐）
curl -fsSL https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | VIYA_INSTALL_LISTEN=127.0.0.1:8181 sh

# 固定安装指定版本
curl -fsSL https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | VERSION=v1.0.1 sh

# 本机已有 /opt/viya/bin/caddy 时跳过核心下载
curl -fsSL https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | SKIP_CADDY_DOWNLOAD=1 sh
```

**常用 systemd 命令：**

```sh
sudo systemctl status viya.service
sudo journalctl -u viya.service -f
sudo systemctl restart viya.service
/opt/viya/bin/viya version                  # 仅输出版本并退出
sudo /opt/viya/bin/viya install-caddy       # 单独下载、更新或修复 Caddy 核心
```

**防火墙与单实例说明：**
- 启用宿主机防火墙时，需放行面板管理端口（仅限局域网）及 Web 服务端口（通常 `80` / `443`）。
- 绑定到指定局域网 IP 时，同一进程会自动附带监听 `127.0.0.1:<端口>`（及 `[::1]`），保障本机健康检查与自反代可用。
- Viya 对数据目录加实例锁，防止重复启动第二套面板；网页端自动重启仅在 systemd 或 OpenWrt procd 托管下触发，手工启动的进程会提示手动重启。

</details>

### Docker Compose

所有持久化数据（SQLite 数据库、证书、静态站点文件、日志、主密钥及网页更新的 Caddy 核心）统一存放在容器内 `/var/lib/viya`，只需挂载单个宿主机目录。仓库内置同名 [`docker-compose.yml`](docker-compose.yml)：

```sh
sudo mkdir -p /opt/viya/data && cd /opt/viya
curl -fsSLO https://raw.githubusercontent.com/ringer520/viya-proxy/main/docker-compose.yml
docker compose up -d
```

```yaml
services:
  viya:
    image: ringer520/viya-proxy:latest
    container_name: viya
    restart: unless-stopped
    environment:
      VIYA_LISTEN: 0.0.0.0:8181
    ports:
      - "8181:8181"       # 面板
      - "80:80"           # HTTP 站点与 HTTP-01 验证
      - "443:443"         # HTTPS 站点
      - "443:443/udp"     # HTTP/3（可选）
    volumes:
      - /opt/viya/data:/var/lib/viya
```

<details>
<summary>Docker 端口冲突、证书验证与持久化注意事项</summary>

- 面板端口冲突时仅修改宿主机映射侧（如 `18181:8181`）；使用 HTTP-01 申请公网证书需确保宿主机 `80` 端口公网可达，否则请改用 DNS-01。
- 在 Docker 内通过右上角 **「引擎正常」** 状态按钮在线或离线更新 Caddy 核心时，新核心会持久化到 `/var/lib/viya/bin/caddy`（重建容器不丢失）；若后续拉取的新镜像内置更新版本，将自动优先使用镜像核心。
- 升级容器请执行 `docker compose pull && docker compose up -d`，**切勿使用 `docker compose down -v`**，以免误删数据卷与 `master.key`。

</details>

### OpenWrt

支持基于 `procd` 的 **amd64 / arm64 / armv7** 设备（不支持 MIPS），SSH 登录路由器后以 `root` 执行：

```sh
wget -qO- https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | sh
# 中国大陆网络加速
wget -qO- https://ghproxy.net/https://raw.githubusercontent.com/ringer520/viya-proxy/main/install.sh | GH_PROXY=https://ghproxy.net/ sh
```

安装完成后访问 `http://路由器IP:8181`，数据位于 `/opt/viya/data`，主密钥位于 `/etc/viya/secrets/master.key`。

<details>
<summary>LuCI 80 端口冲突处理、固定版本与空间要求</summary>

OpenWrt 默认由 LuCI（`uhttpd`）占用 `80` 端口。若需 Viya 使用 `80 / 443`，可将 LuCI 迁至 `8080`，或在面板 **「Web 服务 → 监听端口」** 修改监听端口：

```sh
uci set uhttpd.main.listen_http='0.0.0.0:8080' '[::]:8080'
uci commit uhttpd && /etc/init.d/uhttpd restart
```

固定版本与端口安装：

```sh
wget -O /tmp/viya-install.sh https://raw.githubusercontent.com/ringer520/viya-proxy/main/deploy/install-openwrt.sh
VERSION=v1.0.1 VIYA_INSTALL_PORT=8181 sh /tmp/viya-install.sh
```

- 依赖 `curl` 或 `wget`、`tar`、`sha256sum`、`netstat`、UCI 与 HTTPS CA 证书（opkg 安装 `ca-bundle`，apk 安装 `ca-certificates`）。
- `/opt` 需为持久化存储；常规面板升级需 `/tmp` 约 48 MiB，首次下载 Caddy 核心需约 96 MiB；升级前自动备份至 `/opt/viya/backups/install-*`。

</details>

## 升级与核心管理

Viya 将**面板控制平面**与**精简版 Caddy 引擎**解耦发布：日常面板迭代仅需更新约 9–10 MB 主程序，无需重复下载 Caddy；只有新增 DNS 插件或 Caddy 上游安全更新时才需独立升级核心。

| 场景 | 推荐方式 |
| --- | --- |
| **面板升级（systemd / OpenWrt）** | 面板 **「面板设置 → 版本与更新」** 一键更新，或重跑 `install.sh`（失败自动回滚） |
| **面板升级（Docker）** | `docker compose pull && docker compose up -d` |
| **Caddy 核心安装 / 更新 / 修复** | 点击面板右上角 **「引擎正常」** 状态按钮一键操作（仅重启 Caddy，面板不掉线，失败自动回滚），或运行 `sudo /opt/viya/bin/viya install-caddy` |
| **完全离线环境升级** | 在 **「面板设置 → 版本与更新 → 离线包上传升级」** 上传 `viya-linux-<arch>.tar.gz`；在右上角 **「Caddy 核心 → 离线上传 Caddy 核心」** 上传 `viya-caddy-linux-<arch>.tar.gz` 或裸 `caddy` 二进制（支持可选 SHA-256 校验与架构预检） |

<details>
<summary>手动离线解压升级与历史旧版（≤ v0.8.0）升级说明</summary>

**命令行离线包升级（systemd）：**

```sh
sha256sum -c sha256sums.txt --ignore-missing
tar -xzf viya-linux-amd64.tar.gz
sudo sh viya-linux-amd64/deploy/install-debian.sh
```

安装器具备 **Caddy 核心不降级保护**：若本机已安装更新版本的 `/opt/viya/bin/caddy` 会自动保留。全新无网机器请同时下载对应 `caddy-v*` 引擎包，并将 `caddy-linux-<arch>` 放入 `viya-linux-<arch>/bin/` 后再运行脚本。

> 注：`v0.9.0` 为过渡兼容版，若当前仍运行 `≤ v0.8.0` 可直接重跑安装脚本或在网页升级。

</details>

## 安全最佳实践

1. **公网 VPS 先绑回环再初始化**：安装时指定 `VIYA_INSTALL_LISTEN=127.0.0.1:8181`，通过 SSH 隧道打开 `http://127.0.0.1:8181` 创建管理员账号：
   ```sh
   ssh -L 8181:127.0.0.1:8181 root@你的服务器
   ```
2. **配好 HTTPS 后开启公网 IP 拦截**：在 **「面板设置 → 访问与安全」** 启用 **「禁止从公网用 IP 打开面板」**：

   | 访问来源 | 处理策略 |
   | --- | --- |
   | 指向面板的已配置域名 | 放行（自动从站点表识别） |
   | 局域网 IP | 放行 |
   | 公网 IP / 未登记域名 | 登录前直接返回 `403` |
   | 本机回环 / SSH 隧道 | 始终放行（保留紧急恢复通道） |

3. **主密钥与反向代理配置**：
   - **独立保管主密钥**：`/etc/viya/secrets/master.key`（Docker 为 `/var/lib/viya/master.key`）用于加密所有 DNS 凭据与告警密钥，勿与配置备份公开存放在一起。
   - **正确设置 `VIYA_TRUSTED_PROXIES`**：若面板前有其他反向代理或 CDN，必须配置可信代理网段，否则登录限流、IP 封禁、访问日志与强制 HTTPS 会失真。

<details>
<summary>防自锁校验与 SSH 紧急恢复</summary>

保存面板访问规则或 IP 封禁规则前，系统会自动用当前请求回放检验；若新规则会锁定自己，请求会被直接拦截。若因网络变更误锁，可通过 SSH 清除访问规则并重启服务：

```sh
python3 -c "
import sqlite3
c = sqlite3.connect('/var/lib/viya/viya.db')
c.execute(\"DELETE FROM panel_settings WHERE key='panel_access'\")
c.commit()"
sudo systemctl restart viya
```

</details>

## 自动化与监控集成

### Prometheus 指标抓取

在 **「面板设置 → 账号 → 受限 API 令牌」** 签发仅含 `read:metrics` 作用域的令牌（仅保存 SHA-256 哈希，不随配置导出），即可直接对接 Prometheus：

```yaml
scrape_configs:
  - job_name: viya
    metrics_path: /api/v1/metrics
    authorization:
      type: Bearer
      credentials: viya_你的受限令牌
    static_configs:
      - targets: ["127.0.0.1:8181"]
```

除 `read:metrics` 外，API 令牌还支持按最小权限授予 `read:config`、`write:static_files`（CI 自动发布静态站点）、`write:ddns` 与 `write:bans`。

### 多通道告警通知

在 **「面板设置 → 通知」** 添加任意数量的通知渠道（飞书、钉钉、企业微信、Telegram、Discord、Bark、ntfy、Gotify、自定义 Webhook），支持按事件（上游故障/恢复、Caddy 异常、DDNS 失败、证书 30 天内到期巡检、磁盘空间、登录封禁）独立订阅与单渠道测试。

### 内网自签 CA 根证书

为局域网站点启用 **「内部自签 HTTPS」** 并应用后，在 **「SSL 证书 → 内网 CA 根证书」** 页面可查看主体、有效期与 SHA-256 指纹，一键下载仅含公钥的 `viya-local-root-ca.crt` 并按内置指南导入各端系统信任库。

## 备份与恢复

服务器备份工具位于 `/opt/viya/scripts/`（仅依赖 Python 3.6+ 标准库）：

```sh
sh /opt/viya/scripts/backup-linux.sh
```

默认归档一致性 SQLite 副本、托管静态站文件、证书与运行数据至 `/var/backups/viya/`（含清单与 SHA-256），默认不包含主密钥、访问日志与 `data/bin/`（保持备份精简与跨架构通用）；安装器升级快照自动保留最近 3 份。

<details>
<summary>完整迁移（含密钥）、校验演练与恢复命令</summary>

```sh
# 停服并包含主密钥的完整迁移备份（输出文件权限 0600，请妥善离机保管）
VIYA_BACKUP_INCLUDE_KEY=1 VIYA_BACKUP_STOP_SERVICE=1 sh /opt/viya/scripts/backup-linux.sh

# 校验与无损演练
sh /opt/viya/scripts/restore-linux.sh --verify /path/to/viya-backup.tar.gz
VIYA_RESTORE_KEY=1 sh /opt/viya/scripts/restore-linux.sh --dry-run /path/to/viya-backup.tar.gz

# 正式恢复（普通不含密钥备份请去掉 VIYA_RESTORE_KEY=1）
VIYA_RESTORE_KEY=1 sh /opt/viya/scripts/restore-linux.sh /path/to/viya-backup.tar.gz
```

恢复前会自动备份当前状态，失败自动回退；可通过 `VIYA_DATA_DIR`、`VIYA_MASTER_KEY_FILE`、`VIYA_BACKUP_DIR` 覆盖默认路径。

</details>

## 从源码构建

需要 **Go 1.27+**、**Node.js 22** 与 **pnpm 9**（前端产物经 `go:embed` 嵌入二进制，运行时无需 Node.js）：

```sh
pnpm --dir web install --frozen-lockfile
pnpm --dir web build
go build ./cmd/viya
```

Caddy 引擎可通过 `./viya install-caddy` 拉取，或在 `build/caddy/` 下使用 `-tags "nobadger,nomysql,nopgx,nobbolt"` 独立编译。

**本地验证套件：**

```sh
go test ./...
VIYA_E2E_CADDY_BIN=/opt/viya/bin/caddy go test -race ./cmd/viya   # 含真实 Caddy 数据面与 RBAC 矩阵 E2E
pnpm --dir web lint && pnpm --dir web typecheck && pnpm --dir web test
python3 -m unittest discover -s scripts -p "test_*.py"
python3 scripts/check_i18n.py
```

另提供零依赖并发压测脚本 `scripts/soak_test.py`（输出 `p50 / p95 / p99` 延迟统计）。推送 `v*` 标签自动发布三架构面板包与多架构 Docker 镜像（发布说明取自 `docs/releases/<tag>.md`）；推送 `caddy-v*` 标签独立构建发布 Caddy 核心包。

## 卸载

```sh
sudo systemctl disable --now viya.service
sudo rm -f /etc/systemd/system/viya.service
sudo rm -rf /etc/systemd/system/viya.service.d /opt/viya
sudo systemctl daemon-reload
```

以上操作保留数据库、证书、站点文件与主密钥；确认不再需要后再删除 `/var/lib/viya`、`/etc/viya`、`/var/log/viya` 与 `/var/backups/viya`。Docker 环境执行 `docker compose down` 即可（持久数据留在 `/opt/viya/data`）。

## 协议

Viya 基于 [MIT License](LICENSE) 开源。
