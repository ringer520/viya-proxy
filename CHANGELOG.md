# 更新日志

每个发布版本的完整说明在 [`docs/releases/`](docs/releases/)。这里只保留一行索引，方便快速跳转；Release 页面的正文也取自同一份文件。

## v0.9.0

[完整说明](docs/releases/v0.9.0.md) — 代理引擎解耦架构落地与平滑过渡版（`build/caddy` 裁剪至 46.9 MB，新增 `viya install-caddy`、独立引擎发布工作流 `caddy-v2.11.7-r1` 与 Docker Caddy 缓存层；`v0.9.0` 压缩包最后一次随包附带精简 Caddy 以保证旧版 `≤ v0.8.0` 可直接网页一键升级，自 `v0.9.1` 起面板包正式拆分至约 7 MB）；修复静态站点文件管理冲突/原子覆盖、配置应用串行化、DDNS 并发更新取消与补跑、日志轮转与监听器隔离、自动封禁限频补刷等后端稳定性问题；新增静态站点文件批量勾选删除；修复全站真实网页巡检发现的 `KeepAlive` 失效、DDNS 记录弹窗重叠、深色主题错误框对比度、移动端实时缩放重排、弹窗 ARIA/Esc 交互与退出登录响应问题。

## v0.8.0

[完整说明](docs/releases/v0.8.0.md) — 移除独立文件服务 / WebDAV 模块（schema v8 → v9，保留静态站点在线文件管理）；修复 `install.sh` 512 KiB 采样测速与双重镜像前缀、网页端检查更新多镜像回退及旧版 `crpm.db` 迁移自冲突；修复多项前后端稳定性与视觉交互问题。

## v0.7.2

[完整说明](docs/releases/v0.7.2.md) — 导入配置不再清空流量统计、`automatic_https.skip` 按监听器计算、外部文件根统一只读；SSE 日志流改为按行续传，自更新校验和改为多镜像多数投票；安装脚本兼容 Python 3.6，镜像探测前移到 OpenWrt 分支之前并补齐多镜像回退与 30 KB/s 低速熔断，安装器备份只保留最近 3 份；Docker 镜像补充 `HEALTHCHECK` 并新增 `docker-compose.yml`。

## v0.7.1

[完整说明](docs/releases/v0.7.1.md) — 网页端自更新改为并发测速优选镜像、低速主动熔断与停滞超时，解决直连 GitHub 受限环境升级缓慢或卡死。无 schema 变更。

## v0.7.0

[完整说明](docs/releases/v0.7.0.md) — 全链路稳定性、安全性与界面交互修复，精简冗余逻辑，Web 服务与四层转发日志统一为点击弹窗查看。无 schema 变更。

## v0.6.10

[完整说明](docs/releases/v0.6.10.md) — 反向代理站点支持自定义上游 `Host` 请求头（`upstream_host`）与 HTTPS 上游 TLS 证书域名 SNI（`upstream_tls_server_name`），解决 Cockpit WebSocket 等上游 Host/SNI 校验问题（#2）；优化 `install.sh` 国内镜像下载回退。启动自动补列，无破坏性迁移。

## v0.6.9

[完整说明](docs/releases/v0.6.9.md) — 反向代理支持「跳过上游 TLS 证书校验」（`upstream_skip_tls_verify`）；优化路由优先级排序、TLS 策略去重、大文件上传超时与全局锁解耦、SSE 日志断点续传及概览流量统计口径对齐。启动自动补列，无破坏性迁移。

## v0.6.8

[完整说明](docs/releases/v0.6.8.md) — 只保留聚合统计：删除 `site_access_events`，新增 `site_error_hours`（站点×小时×状态码），异常定位改为计数视图，站点访问记录改读日志文件。修正概览流量图（p90 封顶、窗口裁剪、本地日切分、KPI 拆 Web 请求与转发连接）。schema 8。

## v0.6.7

[完整说明](docs/releases/v0.6.7.md) — 修复 v0.6.6 升级回归：旧 generation 记录匹配不上导致轮转日志被重采、流量重复计数。新增旧游标兼容与按文件类型过滤；附数据重建说明。无 schema 变更。

## v0.6.6

[完整说明](docs/releases/v0.6.6.md) — 修复流量统计「重启 / 升级后归零」：Caddy 日志按 logger 分流、采集游标改为按文件独立并自愈越界、配置恢复不再清空 L4 流量、概览展示保留期内累计值。无 schema 版本变更，`traffic_files` 启动时自动补列。

## v0.6.5

[完整说明](docs/releases/v0.6.5.md) — 修复文件与共享生成错误挂载地址、消除监听默认值文档矛盾、自更新不再吞掉 Caddy 引擎替换失败；文档版本纳入发布门禁；补齐社区文件与仓库门面。无数据库迁移。

## v0.6.4

[完整说明](docs/releases/v0.6.4.md) — 安全重启（受管环境检测 + 退出码 75）、配置变更审计 `config_audit`、请求 ID 贯穿。schema 6 → 7。

## v0.6.3

[完整说明](docs/releases/v0.6.3.md) — 双监听（具体局域网 IP 自动补回环，同一进程一套会话）、命令行参数边界、单实例锁、启动自检与可观测性。无迁移。

## v0.6.2

[完整说明](docs/releases/v0.6.2.md) — 移除配置历史功能与死代码、备份瘦身、恢复点保留 5 个。schema 5 → 6，`config_revisions` 被删除。

## v0.6.1 / v0.6.0

[0.6.1](docs/releases/v0.6.1.md) · [0.6.0](docs/releases/v0.6.0.md) — 「文件与共享」产品化改造，替换旧文件服务；公网 HTTPS WebDAV 与局域网 NAS 反代。

## v0.5.x 及更早

[v0.5.3](docs/releases/v0.5.3.md) · [v0.5.2](docs/releases/v0.5.2.md) · [v0.5.1](docs/releases/v0.5.1.md) · [v0.5.0](docs/releases/v0.5.0.md) · [v0.4.0](docs/releases/v0.4.0.md) · [v0.3.1](docs/releases/v0.3.1.md)
