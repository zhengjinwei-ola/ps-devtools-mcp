# PS DevTools 运维控制台

控制台只在 HTTP 模式下启用。移出私有配置文件、取消可能存在的旧 `PS_DEVTOOLS_ADMIN_SOCKET` 和显式配置路径，再重启即可关闭控制台、热更和调用审计。此前写入的版本和审计仍保存在 `config` 库的专用表。只需恢复行数限制时，从「配置版本」回滚到已知版本，等待「实际生效」更新。首次发布前需要可回滚的基线时，先发布 500 行版本。

## 迁移和权限

由 MySQL 8.0 迁移身份执行 [原始 SQL](../migrations/001_init_ps_devtools.sql)。进程启动时只打开独立连接池，按需连接已有的 PartyStar 测试 `config` 库（不建库）。应用使用独立账号，不复用 `normal`。只对下面四张表授权，不使用 `config.*`，将示例主机替换为实际受限来源。部署前务必检查 MCP 业务查询和其他服务账号：`config.*` 的既有授权自动覆盖新表，表名前缀不是权限隔离；对不应访问审计表的账号，应使用单独的最小权限账号，不得继续以库级授权运行。

```sql
GRANT SELECT, INSERT ON config.ps_devtools_config_versions TO 'ps_devtools_app'@'app-host';
GRANT SELECT, UPDATE (version_id) ON config.ps_devtools_config_current TO 'ps_devtools_app'@'app-host';
GRANT SELECT, INSERT ON config.ps_devtools_admin_audit TO 'ps_devtools_app'@'app-host';
GRANT SELECT, INSERT, DELETE ON config.ps_devtools_mcp_calls TO 'ps_devtools_app'@'app-host';
```

复制 [配置模板](../config/admin-console.example.json) 到安装目录下的 `configs/admin-console.json`，以服务账号持有，权限 `0600`（只读可设 `0400`），并放在受信目录下。填写控制台域名和专用 MySQL 账号及密码；真实文件不进 Git，不将 DSN 写入日志。模板使用占位地址与凭据，库名为 `config`；部署时在私有文件中填入实际的 PartyStar 测试库地址。配置于启动时读取，变更凭据需重启；存库的查询上限仍由后台热更。

```sh
# 在安装目录以服务账号运行；首次创建时使用，不覆盖已有配置。
test ! -e configs/admin-console.json && test ! -L configs/admin-console.json &&
  install -m 0600 config/admin-console.example.json configs/admin-console.json
```

默认启动脚本自动发现该路径，不需要在 `service.env` 添加控制台变量。非默认路径才设置 `PS_DEVTOOLS_ADMIN_CONFIG`；文件模式整体优先，不与旧变量混用，选定文件不可读或无效会拒绝启动。没有选定配置文件时兼容旧的 `PS_DEVTOOLS_ADMIN_SOCKET`、`PS_DEVTOOLS_ADMIN_ORIGIN` 和 `PS_DEVTOOLS_ADMIN_MYSQL_DSN`。

## 认证代理

为 socket 创建由服务用户持有的专用目录。代理同用户时可用 0700。代理使用独立用户时，可用受限共享组及 setgid 0750，socket 为 0660。只有服务和管理认证代理应能访问它。HTTP MCP 代理和管理认证代理采用隔离的路由和访问权限。正式代理只在明确的管理站点上转发到 Unix socket，并保持原始浏览器 Origin 供写请求校验。

代理必须在转发前清除来访的 `X-Devtools-Admin-Actor`、`X-Devtools-Admin-Role`、`X-Devtools-Local-Token`、`Authorization` 和 `Proxy-Authorization`，核验公司身份并显式映射角色，再注入唯一的 `X-Devtools-Admin-Actor` 和 `X-Devtools-Admin-Role`。角色限定为 `viewer` 或 `admin`。无映射时由代理拒绝。每次访问均接受会话鉴权，浏览器写请求还需匹配设置的 Origin 与管理 API 发放的 CSRF token。正式环境保持 `PS_DEVTOOLS_ADMIN_LOCAL_TOKEN` 为空。

旧变量模式下的本地替身可使用至少 16 字节假值 `PS_DEVTOOLS_ADMIN_LOCAL_TOKEN`，只允许回环 Origin；私有文件模式不接受该字段或变量。隔离联调直接通过 socket 模拟认证代理断言，不代表真实代理已接入。

### 挂载子路径

页面可挂在站点根目录，也可挂在 `https://dev.partystar.cloud/ps-devtools/admin/` 这样的子路径。子路径入口必须带末尾 `/`；将不带 `/` 的入口重定向到带 `/` 的版本。管理认证代理转发至 Unix socket 时，只剥掉 `/ps-devtools/admin` 前缀并保留查询参数，例如将 `/ps-devtools/admin/api/calls?tool=query_test_db` 转成 `/api/calls?tool=query_test_db`。不要代理站点根路径的 `/api/` 或改动 `/ps-devtools/mcp`。

同域挂载不等于隔离。所有后台资源和 API 仍需通过管理认证代理，只有该代理（以及服务自身）应有 socket 访问权。对 ps-dev 同域部署，`origin` 为 `https://dev.partystar.cloud`，不含路径；代理应保留真实浏览器 `Origin`。在接入真实会话校验和角色映射前，不开放后台路由。

## 运行与故障

运行态每两秒读取发布版本。启动基线为 500 行，刷新失败保留此前有效版本。仅直连 MySQL 的 `query_test_db` 消费快照，HTTP 查询后端显示不支持。发布返回 `commit_unknown_read_current` 时先读当前版本和操作审计，再决定是否重试。

调用审计按进程统计丢弃和写入失败。仅记录 HTTP 已鉴权且进入 SDK 工具分发的调用。共享 MCP token 记录的是配置名。调用记录默认显示最近 24 小时，保留清理以 30 天为阈值并分批执行。计数随进程重启归零。部署概览的 Flow 已受理状态只表示触发请求已受理。

`GET /api/calls/series` 按 `15m`、`1h`、`6h`、`24h`、`7d` 窗口返回 UTC 对齐分时桶、同一只读快照内的最近秩 `P50`/`P95`/`P99`（超过 10,000 条样本时省略分位并标记 `sample_limit_exceeded`）以及最多 20 条脱敏慢调用元数据，同筛选条件缓存 15 秒并合并并发请求。`GET /api/events` 提供进程内有界（最多 1,000 条）脱敏事件流与重启/淘汰断点标记。配置中心提供启动基线、已发布版本与实际生效快照三方对照、可视 TestBot 预留号段构建器（严格拒绝重复 JSON 键、未知字段、重叠与超 100 号码）以及发布/回滚前逐字段 Diff 预览。

## Test Lab 配置

配置中心的 Test Lab 项存入既有版本的 `settings_json.test_lab`，复用草稿校验、发布审计和回滚。缺少该字段的历史版本使用下表的启动基线。数值均为整数，默认预算还须小于或等于单 Run 预算上限。

| 字段 | 启动基线 | 可发布范围 |
| --- | ---: | --- |
| `enabled` | 关闭 | 开启或关闭 |
| `concurrency` | 4 | 1–4 个并发 Run |
| `default_budget` | 16 | 1–16 次调用 |
| `max_budget` | 64 | 1–64 次调用 |
| `requests_per_minute` | 64 | 1–64 次/分钟，显式与旧入口共享 |
| `idle_timeout_minutes` | 30 | 1–30 分钟 |
| `retention_days` | 30 | 1–30 天 |

发布和回滚沿用运行态热刷新。已经创建的 Run 保留创建时的预算。停用后，新 Run 和新显式业务请求被拒绝，已受理请求继续收口，报告、停止和核查入口仍可用，未决租约继续约束旧入口。配置中心展示已发布开关与实际状态。排查时可同时读取 `GET /api/config/current` 的 `settings.test_lab` 和 `test_lab_status`，或从 Lab 页面读取 `GET /api/lab/status`。工具发现和调用可用性需分别核对。

## 隔离验收

`node --test scripts/test-admin-paths.cjs` 校验根路径和子路径下的静态资源、API、分页及写请求路径，无需额外 npm 依赖。

`bash scripts/test-admin-local.sh` 使用本机 Unix Docker socket 和已经存在的 `mysql:8.0` 镜像，以临时容器执行迁移，并使用一次性 MySQL 数据和回环端口。要求本地 Go 1.25+ 及已缓存的模块。若 Go 前置命令为旧版本，可将 `PS_DEVTOOLS_LOCAL_GO` 指向已安装的 Go 1.25+ 二进制，并使用与它匹配的 `GOROOT` 或取消旧 `GOROOT`。

脚本串行执行最小权限、并发发布冲突和事务失败回滚，再启动真实服务，通过 Unix HTTP 管理 API 和 SDK Streamable HTTP 客户端验证发布、热更、工具结果、调用审计、回滚和故障降级。脚本结束时清理本次创建的临时容器、卷和目录。共享实例迁移、公司认证接入以及部署后验收分别执行。
