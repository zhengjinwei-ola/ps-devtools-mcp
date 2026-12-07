# PS DevTools MCP

面向 004 旧服务测试机（`ps-sg-dev-001`）的受限运维 MCP。提供：

- `query_test_db`：查询 `xianshi`（engine 1）或 `config`（engine 3），只允许单条有界只读 SQL；
- `query_test_redis` / `inspect_test_redis`：查询 004 本机 Redis，只开放有界只读命令；
- `list_test_log_sources` / `search_test_logs` / `trace_test_logs`：通过同机日志 MCP 查询白名单日志并脱敏；
- `get_test_user_snapshot`：读取固定的非敏感用户、VIP 与背包诊断字段。
- `list_test_deploy_services` / `list_test_deploy_processes` / `plan_test_deployment`：查看白名单部署目标；
- `deploy_test_service`：兼容保留的同步部署入口；
- `deploy oversea-server`：PHP 服务，部署 = 在 webroot 仓库执行 `git pull`（等价于运维 `sea` alias）同步代码后重启选中的 `xs.*` 进程组，无构建与备份回滚；
- `start_test_deployment` / `get_test_deployment_status` / `get_test_deployment_logs` / `cancel_test_deployment`：异步启动、查询或取消部署任务；
- `get_recent_deployments`：查看最近 50 条结构化部署记录；配置 `PS_MCP_DEPLOY_HISTORY_PATH` 后历史落盘，MCP 进程重启仍可查询；
- `get_test_process_status` / `restart_test_process`：查询或重启白名单 Supervisor 进程。
- `get_mcp_info`：查看 MCP 自身版本、构建 revision、传输方式、监听地址、PID 与运行时长；
- `tail_test_process_logs`：读取白名单 Supervisor 进程 stdout/stderr 日志的尾部若干行（每行截断并脱敏）；也可传入服务端配置的 `log_files_root` 内的裸文件名。
- `list_test_log_files`：列举服务端配置的 `log_files_root` 下的普通日志文件（只读元数据，按修改时间倒序，跳过符号链接）。
- `list_testbot_endpoints` / `call_testbot_api`：自动登录配置的测试用户并调用预登记用户接口。
- `call_test_readonly_api`：从 004 发起任意 HTTP/HTTPS 请求，支持自定义 URL、方法、参数、Header 和请求体。

部署脚本成功但部署后健康探针失败时，任务终态为 `deployed_unhealthy`（不自动回滚）；探针按 `PS_MCP_DEPLOY_SMOKE_CONFIG` 配置（见 `config/deploy-smoke.example.json`），未配置的服务保持原行为。

服务不提供 Shell 或任意文件路径。`call_test_readonly_api` 是仅供已认证使用者调试测试环境的通用 HTTP 客户端，可访问 004 能够连接的任意 HTTP/HTTPS 地址。日志文件读取能力只有 `tail_test_process_logs` 与 `list_test_log_files`：路径与 glob 只来自服务端白名单配置（`PS_MCP_PROCESS_LOGS_CONFIG`，见 `config/process-logs.004.example.json`），不接受调用方传入路径；按文件名取尾部时也只允许 `log_files_root` 内不含路径分隔符的裸文件名（lstat 校验为普通文件，符号链接与目录一律拒绝），仍不开放 `/home/ecs-user/log/*.log` 这种任意路径读取。部署与重启工具只能调用 004 本机固定路径的部署脚本，并由脚本再次校验主机、服务、进程和目录白名单。异步任务脱离单次 HTTP 请求运行，同一服务只允许一个任务。数据库密码和 MCP Token 只能放在权限受限的部署环境文件中，禁止提交到 Git。

TestBot 的手机号和密码仅从环境变量读取，业务 Token 只缓存在进程内存。接口必须在
`config/testbot.test.json` 中预登记；副作用接口还要求 `confirm_side_effect=true`。
旧 Partystar 接口若经过 Fire 中间件，可在端点配置中启用
`legacy_firewall_signing`；TestBot 会复用 `login_query` 的客户端公共参数，并动态生成
`_timestamp` 与 `_sign`，调用方不能自行覆盖这些签名参数。

### 多账号 TestBot（实验功能，默认关闭）

- `create_testbot`：`mode=login` 用手机号和密码走 004 的密码认证，区号仍使用服务端配置。号段外的已有测试账号须由运维在私有服务环境中通过 `PS_MCP_TESTBOT_LOGIN_MOBILES_JSON`（手机号字符串的 JSON 数组）逐个授权；未配置时不新增登录权限。`mode=auto`（默认）在号段内通过只读预检选择注册或登录，号段外获授权后只走密码登录，失败不发码、不回退注册。只有预留号段内的号码可注册。新号依次请求验证码、调用 `/go/ps/account/mobileRegister` 注册、用本次登录态调用 `/account/setPassword`，再用 `/account/passwordLogin` 核对同一 UID。现有账号不走设密。注册已返回 UID 但后续失败时，报告保留 UID 和失败阶段，不开放 Bot 会话，也不自动重试。
- `call_testbot_request`：携带指定 Bot 的会话调用固定 004 测试域名下已配置的 App 路由，支持 GET/POST、嵌套 JSON（`json_body` 为 JSON 字符串）或表单。可选 `client_version`（如 `3.14.0.0`），仅为本次请求设置 App 版本，不传保留 `3.8.0.0`，不影响 Bot 登录。不用逐接口登记。所有未分类请求（包括 GET）均需 `confirm_side_effect=true`，不自动重试。
- `get_testbot_run_report`：返回当前运行的 Bot 清单和已记录步骤（JSON + Markdown）。HTTP 响应不代表业务断言通过；报告不记录手机号、验证码、凭据或原始请求体。

仅在确认短信走 dev 测试通道、号码段专供该实例后，设置 `PS_MCP_TESTBOT_PREFLIGHT_AREA`、`PS_MCP_TESTBOT_PREFLIGHT_RANGES_JSON` 和服务端私有 `PS_MCP_TESTBOT_RUN_VERIFY_CODE`。新 TestBot 仅支持启用 Token 鉴权的 HTTP 模式；所有有效 MCP Token 共用同一个运行和脱敏报告，不需要额外指定 owner。配置值放权限受限的环境文件，不提交 Git。当前每进程一个运行，最多 64 次业务请求；重启不保留会话或报告，也不会清理已创建的账号。

不配置时沿用 `/go/ps/`。可通过 `PS_MCP_TESTBOT_RUN_ROUTE_PREFIXES_JSON` 配置多个已核实的 App 路由段，例如 `'["/go/ps/","/profile/"]'`（`/profile/` 仅为示例）；配置会替换默认值。调用方只能传路径，不能改变域名；不允许根路径授权、MCP 等保留路由或重定向。

启用 TestBot 时必须由服务端私有环境注入 `PS_MCP_TESTBOT_RUN_VERIFY_CODE`，接受 4–8 位数字，无默认值。不要把实际值写入 Git、日志或 MCP 请求。

首次设密的测试密码由 004 私有环境变量 `PS_MCP_TESTBOT_REGISTRATION_PASSWORD` 提供。缺失时新号在发码前停止，已有号仍可用 `password` 参数登录。设密是注册流程内的固定调用，不扩大通用请求的允许路径。验收大区需按注册 UID 回查 `xs_user_bigarea`。

### 批量候选只读预检（默认关闭）

`preflight_testbot_candidates` 接收 `area`（区号字符串）和 `numbers`（1–16 个不重复号码字符串），只使用固定 004 域名的签名 App 请求调用 `POST /account/mobileExist`。返回 `candidates`，每项只有从 1 开始的 `index` 和 `status`：`candidate`、`exists`、`signup_disallowed` 或 `unknown`（查询失败或字段缺失）。整批校验通过后才发起查询。

仅在启用 HTTP Token 鉴权后，通过服务端私有环境的 `PS_MCP_TESTBOT_PREFLIGHT_AREA` 和 `PS_MCP_TESTBOT_PREFLIGHT_RANGES_JSON` 定义预检和注册范围。额外登录账号配置不会扩大预检或注册范围；仅授权专用测试账号，更新后需重启服务。不再配置注册池。以下仅为格式示例，实际配置必须使用运维确认预留的 004 测试号段：

```sh
PS_MCP_TESTBOT_PREFLIGHT_AREA=99
PS_MCP_TESTBOT_PREFLIGHT_RANGES_JSON='[{"prefix":"55501000","from":2,"to":4}]'
```

`prefix` 为 4–13 位 ASCII 数字，不能以 `0` 开头；`from` 和 `to` 为 `0`–`99` 的整数，表示闭区间内的两位后缀（例如 `2` 对应 `02`）。范围不能重叠，总共最多授权 100 个号码；请求仍须提供完全匹配的区号，且单批最多 16 个号码。HTTP 模式下，未设置或留空新变量时不注册 TestBot 号码工具；非空但无效的配置会阻止启动。stdio 模式忽略预检配置，不注册该工具。旧的 `PS_MCP_TESTBOT_PREFLIGHT_NUMBERS_JSON` 和 `PS_MCP_TESTBOT_RUN_NUMBERS_JSON` 不再读取。

不查询未预留号码：上游 PHP 会记录号码及已存在的账号记录。预检不发码、不登录、不注册，也不验证短信路由、注销限制或保证号码之后仍可注册。

## 架构

```text
Claude/Codex -> GateShell 或 HTTPS -> ps-devtools-mcp (004)
                                      |- MySQL RDS（只读事务）
                                      |- 127.0.0.1:6379（只读命令白名单）
                                      `- 本机日志 MCP（路径白名单 + 脱敏）
```

日志能力复用 `psl-test-logs-mcp` 的安全后端；在 004 使用本仓库的 `config/log-sources.004.example.json`，不要开放 `/home/ecs-user/log/*.log` 这种全局 glob。

## 构建与测试

```bash
go test ./...
go vet ./...
go build -o bin/ps-devtools-mcp ./cmd/ps-devtools-mcp
```

## 004 部署环境

`configs/service.env` 至少配置：

```text
PS_TEST_DB_HOST=<test-rds-host>
PS_TEST_DB_PORT=3306
PS_TEST_DB_USER=<readonly-user>
PS_TEST_DB_PASSWORD=<secret>
PS_TEST_DB_XIANSHI_DATABASE=xianshi
PS_TEST_DB_CONFIG_DATABASE=config
PS_TEST_REDIS_ADDRESS=127.0.0.1:6379
PS_TEST_REDIS_DATABASE=0
PS_LOG_MCP_COMMAND=/home/ecs-user/webroot/psl-test-logs-mcp/bin/psl-test-logs-mcp
PS_LOG_MCP_ARGS_JSON='["--config=/home/ecs-user/webroot/psl-test-logs-mcp/configs/sources.json"]'
PS_MCP_TESTBOT_CONFIG=/home/ecs-user/webroot/ps-devtools-mcp/config/testbot.test.json
PS_TESTBOT_AREA=<mobile-area>
PS_TESTBOT_MOBILE=<secret>
PS_TESTBOT_PASSWORD=<secret>
PS_MCP_SLACK_DEPLOY_WEBHOOK_URL=https://hooks.slack.com/triggers/<secret>
```

可选功能配置（默认关闭）：

```text
PS_MCP_DEPLOY_HISTORY_PATH=/home/ecs-user/webroot/ps-devtools-mcp/data/deploy-history.jsonl
PS_MCP_DEPLOY_SMOKE_CONFIG=/home/ecs-user/webroot/ps-devtools-mcp/config/deploy-smoke.json
PS_MCP_PROCESS_LOGS_CONFIG=/home/ecs-user/webroot/ps-devtools-mcp/config/process-logs.004.json
```

分别启用部署历史落盘、部署后冒烟检查（失败终态 `deployed_unhealthy`）与 Supervisor 进程日志尾部读取。示例见 `config/service.env.example` 与 `config/` 下同名示例文件。

配置 Slack Incoming Webhook（`/services/`）或 Workflow Trigger（`/triggers/`）后，同步和异步部署都会发送编译、部署及最终结果通知。异步状态会分别记录各阶段 Slack 投递的 `sent`、`failed` 或 `disabled` 状态。Webhook URL 属于密钥，只能放在权限受限的部署环境文件中；通知失败不改变部署结果。

HTTP 模式还需配置：

```text
PS_MCP_TRANSPORT=http
PS_MCP_LISTEN_ADDR=127.0.0.1:18081
PS_MCP_AUTH_TOKENS_JSON='{"alice":"<64-hex-token>"}'
```

部署账号应只有目标日志读取权限，数据库账号应为数据库级只读账号。Redis 即使当前无密码，客户端仍只开放代码白名单中的查询命令。

## 本地 stdio 注册

本机启动器通过 GateShell 选择 004，并在远端加载 `service.env`：

```json
{
  "mcpServers": {
    "ps-devtools": {
      "command": "/Users/oswin/ola/ps-devtools-mcp/scripts/run-local-unified-mcp.sh"
    }
  }
}
```

## 004 HTTPS 注册

004 复用 `dev.partystar.cloud` 的现有 TLS 虚拟主机，并通过精确路径
`/ps-devtools/mcp` 暴露本服务，避免影响该域名下已有项目路由：

```text
Codex -> https://dev.partystar.cloud/ps-devtools/mcp
      -> Nginx -> http://127.0.0.1:18081/mcp
      -> ps-devtools-mcp
```

部署文件：

- `deploy/supervisor/ps-devtools-mcp.conf`：HTTP MCP 常驻进程；
- `deploy/nginx/ps-devtools-mcp.location.conf`：加入现有 HTTPS `server` 块的精确路由。

部署前确认 `configs/service.env` 权限为 `0600`，并已设置
`PS_MCP_TRANSPORT=http`、`PS_MCP_LISTEN_ADDR=127.0.0.1:18081` 和
`PS_MCP_AUTH_TOKENS_JSON`。先执行 `nginx -t`，通过后再 reload；不得将
`18081` 的裸 HTTP 端口暴露到公网。

Codex 使用环境变量提供 Bearer Token：

```toml
[mcp_servers.ps-devtools-remote]
url = "https://dev.partystar.cloud/ps-devtools/mcp"
bearer_token_env_var = "PS_DEVTOOLS_REMOTE_TOKEN"
```

## 安全限制

- SQL：仅 `SELECT`、`SHOW`、`DESCRIBE`、`DESC`、只读 `EXPLAIN/WITH`；`SELECT/WITH` 强制数字 `LIMIT`。
- Redis：拒绝写命令和 `KEYS`、`HGETALL`、`SMEMBERS`、`INFO` 等无界命令；范围/扫描最多 500 项。
- 日志：source 与路径只由服务端配置；查询按字面量匹配，限制文件数、扫描量、返回条数和输出大小，并对敏感内容脱敏。
- 进程日志尾部：source 与文件路径只由服务端白名单配置（glob 支持多实例进程）；限制每次读取的文件数、行数与单行字节数，逐行截断并脱敏，不接受调用方传入文件路径。
- HTTP MCP：必须使用 Bearer Token，默认只监听 loopback，公网访问必须经过可信 HTTPS 反向代理。
- 通用 HTTP 调用：不限制目标地址、方法、参数、Header 或请求体；保留 12 秒超时、64 KiB 请求体、2 MiB 响应上限和响应敏感字段脱敏。

从 `psl-devtools-mcp` 继承的基线说明保留在 `docs/psl-devtools-baseline.md`，仅供实现追溯，不能作为 004 部署配置使用。
