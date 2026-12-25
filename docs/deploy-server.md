# 004 测试机：Flow 部署与 Supervisor 运维

## 当前代码部署入口：云效 Flow

`start_test_deployment` 向现有 004 流水线发送一次通用 Webhook 请求。它不在 004 拉代码、编译或发布，不使用 Flow OpenAPI，也不会因合并自动触发。`deploy_test_service` 已退役，`cancel_test_deployment` 指引在 Flow 控制台取消。MCP 自身不在此部署白名单中。

| MCP 服务名（兼容旧名） | 受限环境文件中的变量 | 启用前核对 |
| --- | --- | --- |
| `partystar`（`psl-be-partystar`） | `PS_MCP_FLOW_PARTYSTAR_WEBHOOK_URL` | `http` 曾按默认值受理，未证明 Webhook 覆盖。 |
| `room`（`psl-be-room`） | `PS_MCP_FLOW_ROOM_WEBHOOK_URL` | 核对流水线实际选项，不从 Supervisor 进程名推导。 |
| `oversea`（`oversea-server`） | `PS_MCP_FLOW_OVERSEA_WEBHOOK_URL` | `http` 只更新 PHP，CMD 依照流水线实际映射。 |
| `banban_server` | `PS_MCP_FLOW_BANBAN_SERVER_WEBHOOK_URL` | 核对 `cli_room_message`、`cli_mysql_to_es`、`cli_mysql_to_nsq` 的实际选项及传参。 |
| `partystar-item` | `PS_MCP_FLOW_PARTYSTAR_ITEM_WEBHOOK_URL` | 核对固定发布目标与默认分支；不接收进程选择。 |

运维将 URL 放入权限为 `0600` 的实际服务环境文件。只允许官方 HTTPS 通用 Webhook 地址；URL 内含凭据，不能用作可展示的控制台链接，不进 Git 或日志。配置对应 URL 即启用该服务，缺 URL 时停用；无需登记进程组合。旧 `PS_MCP_FLOW_VERIFIED_TARGETS_JSON` 已不再读取，可从服务环境文件移除。

- `partystar`、`room`、`oversea`、`banban_server` 调用时显式提供 `processes`。MCP 只校验格式及数量（1–32 个不重复的选择器，每项 1–128 字符，以字母或数字开头，其后可含字母、数字、点、下划线及连字符）。仅发送 `DEPLOY_SERVER`：单选为字符串，多选为按请求顺序编码的紧凑 JSON 数组字符串。不校验是否属于某个流水线的选项，也不主动回落到默认目标。
- `partystar-item` 固定目标：省略 `processes` 或传 `[]`，发送 `{}`；非空选择会被拒绝。
- 示例：`{"service":"room","processes":["http","rpc"]}` 生成 `{"DEPLOY_SERVER":"[\"http\",\"rpc\"]"}`。用 `plan_test_deployment` 预览，不发请求。云效是否实际覆盖运行选择变量须通过同次运行的参数或部署日志确认；若忽略覆盖，可能使用默认目标。
- `list_test_deploy_services` 列出已配置 URL 的服务；`list_test_deploy_processes` 不读取云效动态选项，对动态服务返回空列表并说明选项由流水线管理，固定目标返回空列表。旧 `skip_tests` 忽略，`keep_backups` 只接受省略、`0` 或旧默认 `3`。
- `triggered` 仅表示 HTTP 2xx 且 Flow 返回 `successful:true`；`rejected` 表示 Flow 明确拒绝；`unknown` 表示结果无法确认。后两种状态也可返回本地记录 ID，不代表工具调用已成功触发。不会自动重发或跟随重定向；结果未知时先到目标流水线查运行记录。
- `deployment_id` 仅指本地触发记录，不是 Flow 运行 ID。状态、日志和最近记录继续支持旧历史以及新触发记录；`completed_at` 指触发请求结束，不是部署完成。不从最新运行推断本次结果，不再由 MCP 运行旧发布 Slack 通知或部署后探针。验收需人工关联同次 Flow 运行、部署日志、实际 revision 与目标进程运行状态。

切换前先确认 MCP 新二进制的独立发布路径、网络出站和流水线绑定；获批后更新私有配置并重启 MCP，核对 `tools/list` 和只读计划，再单独获准触发。若要撤回，移除相应服务 URL（或清空所有 URL）并按批准重启 MCP；不恢复本机发布路径。历史可继续保留。

## Test Lab 部署与回退

升级统一号段前，核对仍需使用的旧独立登录白名单账号，由运维将确认为测试专用并允许纳入统一范围的号码加入「配置中心 → TestBot 预留号段」，保留需要的原有号段。单号使用前缀加相同的起止尾号；发布后待实际生效。旧 `PS_MCP_TESTBOT_LOGIN_MOBILES_JSON` 不再读取，也不会自动迁移。未迁入的号段外账号不能再登录或使用受该策略约束的会话，但既有 Test Lab 账号池记录和报告不会删除。不要把密码写入配置中心。

Test Lab 复用已解析的控制台 MySQL 连接，schema 固定为 `config`。现有控制台连接必须可用，HTTP 进程必须已能提供带鉴权的 TestBot 服务。沿用该 MySQL 身份，为其补充下列 DML 权限。由独立迁移身份在目标库应用 [003](../migrations/003_test_lab.sql)，服务启动期间不执行 DDL。通用业务查询身份不应获得这三张表的权限。

| 表 | 运行权限 |
| --- | --- |
| `config.ps_devtools_lab_bot` | SELECT、INSERT、UPDATE |
| `config.ps_devtools_lab_run` | SELECT、INSERT、UPDATE、DELETE |
| `config.ps_devtools_lab_step` | SELECT、INSERT、UPDATE、DELETE |

现有 Supervisor 服务以部署账号运行。密钥保存在该运行身份的 OS 账号主目录下的 `.ps-devtools-testlab/account.key`，目录权限为 `0700`，文件权限为 `0600`，均由实际服务账号持有。该位置随进程重启保留，发布脚本更新安装目录期间也保留。新安装首次具备启用条件且没有账号索引记录时，服务原子创建密钥。有索引记录但密钥缺失、不可读或不合规时，启用会被阻止。

如已有账号索引，经授权的运维人员应在启用新版本前，从原私有部署材料保留旧账号密钥的原始字节，按上述归属与权限原子安装到持久路径。保持原有编码和换行状态，密钥材料禁止进入 Git、日志、数据库或配置接口。现有索引无法独立确认格式合规的文件是否包含原密钥，运维需要确认恢复材料的来源。找不到原密钥时保留现有数据，等待授权恢复原私有材料。切换到新版本后，服务环境可移除旧的 `PS_MCP_TEST_LAB_ENABLED`、`PS_MCP_TEST_LAB_MYSQL_DSN` 和 `PS_MCP_TEST_LAB_ACCOUNT_KEY`。启用无需新增变量。

迁移就绪后从配置中心发布 Test Lab 开关，分别检查实际状态、已鉴权的 `tools/list` 与会校验运行态的工具调用。缺库、缺表或密钥不可用时查看实际状态，其他 MCP 功能仍按各自依赖工作。运行回退使用配置中心发布关闭开关或回滚到关闭的版本。保留三张表、未决租约与密钥供报告及核查使用。旧二进制的配置解析器会拒绝含 `test_lab` 的版本，若要回退二进制，须由授权运维先确认当前版本数据与旧程序兼容。

## 历史脚本（MCP 仅保留 Supervisor 查询与独立重启）

下文记录迁移前 `deploy-server.sh` 的行为，供追溯；其中发布命令、安装与接入说明不再是当前发布操作指引，不作为 Flow 故障兜底。`get_test_process_status` 和 `restart_test_process` 继续使用固定脚本的 `status` 和 `restart`，不构建或更新代码。

## 安装位置

源码位于：

```text
ps-devtools-mcp/scripts/deploy-server.sh
```

验证完成后安装到 004：

```text
/home/ecs-user/sh/deploy-server.sh
```

安装属于测试环境写操作，必须单独批准，不能通过文档示例自动执行。

## 命令

列出白名单服务：

```bash
./sh/deploy-server.sh list
```

列出服务当前已注册的 Supervisor 进程：

```bash
./sh/deploy-server.sh processes psl-be-partystar
./sh/deploy-server.sh processes psl-be-room
```

预览部署计划：

```bash
./sh/deploy-server.sh plan psl-be-partystar http cmd.activity
```

部署一个或多个进程：

```bash
./sh/deploy-server.sh psl-be-partystar http
./sh/deploy-server.sh deploy psl-be-partystar rpc cmd.user_exp
```

默认只保留每个服务最近 3 份成功部署备份。可在特殊情况下显式调整：

```bash
./sh/deploy-server.sh deploy psl-be-partystar http --keep-backups 5
```

`psl-be-partystar` 支持以下选择器：

- `http`：`go.ps_http`
- `rpc`：`go.ps_rpc`
- `cmd.<name>`：`go.ps_cmd.<name>`
- 精确的 `go.ps_http`、`go.ps_rpc` 或 `go.ps_cmd.<name>`
- `all`：所有已注册的上述 Partystar 进程

`psl-be-room` 支持以下选择器：

- `http`：`room.http`
- `rpc`：测试环境单一进程 `room.rpc`
- `cmd.<name>`：`room.cmd.<name>`，名称允许仓库既有的点号分段
- 精确的 `room.http`、`room.rpc` 或 `room.cmd.<name>`
- `all`：所有已注册的上述 Room 进程

`oversea-server`（PHP）支持以下选择器：

- `xs.<group>`：Supervisor 进程组名直传，如 `xs.admin`、`xs.cmd`、`xs.room.proc`
- `all`：所有已注册的 `xs.*` 进程组（多进程组自动收敛为组名）

部署 `oversea-server` 不走 Git worktree、构建、备份和回滚：在 webroot 仓库 `/home/ecs-user/webroot/psl-be-oversea-server` 执行 `git pull`（等价于运维 alias `sea="cd /home/ecs-user/webroot/psl-be-oversea-server && git pull"`；alias 对非交互 bash 不可见，脚本直接执行等价 git 命令，并使用与 worktree 拉取相同的固定 ssh key 认证）同步 PHP 代码，然后重启选中的 `xs.*` 进程组；HTTP 部分由 php-fpm 直接使用新代码，无需重启。`git pull` 失败时中止部署且不重启任何进程组。仅重启不更新代码时使用 `restart` 动作。

`ps-devtools-mcp` 支持以下选择器：

- `ps-devtools-mcp`：自举部署 MCP 服务自身
- `all`：同上（单一进程）

配置现有 Slack Webhook 后，自部署的成功通知由部署脚本在 Supervisor 确认进程 `RUNNING` 后发送，避免 MCP 重启时丢失。通知失败不会触发回滚。部署 ID 查询行为不变。发布此修复时，需要同步更新 004 上实际执行的部署脚本，不能只更新 MCP 二进制。

同一次部署可传多个选择器；每个服务只拉取和编译一次，再统一重启选中的进程。

## 部署规则

- 只允许在 004 测试机 `192.168.35.221` 运行。
- 当前白名单包含 `psl-be-partystar`、`psl-be-room`、`ps-devtools-mcp` 和 `oversea-server`。
- 固定构建 `origin/dev` 的精确 commit。
- GitHub HTTPS remote 仅在部署命令内改写为 SSH，并显式使用 004 的 `id_rsa` 部署密钥和 `BatchMode` 完成非交互式拉取，不依赖登录会话的 ssh-agent，也不永久修改仓库 remote。
- 使用临时 Git worktree，不修改服务器常驻仓库的工作副本。
- 部署流程不运行仓库测试，只执行 Linux 构建、备份、替换、重启和进程状态检查；`--skip-tests` 仅为兼容旧调用保留。
- 构建显式设置测试机的 Go PATH、GOPATH、模块缓存和构建缓存，并跳过仅供 reviewdog 使用的 PR 查询，避免依赖 Supervisor 的精简环境或 GitHub CLI 登录态。
- 使用仓库锁定的 submodule commit，不执行远程 submodule 漂移更新。
- 编译后统一同步二进制、配置、i18n、public 和 template 资源。
- 已注册进程复用 004 当前 Supervisor 配置，不拆分或覆盖历史聚合配置。
- 新增的 `go.ps_cmd.*` 进程从仓库对应配置生成 004 测试配置并注册。
- 仓库删除的配置不会自动删除或停止 004 上的进程。
- 部署失败时恢复文件备份、移除本次新增的 Supervisor 配置并尝试恢复进程。
- 部署成功后删除超出保留数量的旧 `backup.*` 目录；失败时不执行清理。

## 接入其他服务

接入新服务时修改脚本中的三个受限位置：

1. `allowed_services` 增加服务名；
2. `configure_service` 增加仓库、目标目录、构建产物和固定 hook；
3. 增加该服务的进程选择器与 Supervisor 配置发现约定。

不接受命令行传入任意仓库路径、目标目录、构建命令或 hook，避免 AI 接入后退化为远程任意命令执行器。
## Supervisor 状态读取与只读服务自动发现

运行机器存在可执行的 `supervisorctl`（支持 `PATH`、`~/.local/bin/supervisorctl`、`/usr/local/bin/supervisorctl`、`/usr/bin/supervisorctl`）时，管理控制台与默认 `Service.Status` 默认使用单次 `supervisorctl status` 批量只读查询（约数十毫秒完成 100+ 进程快照，避免逐进程串行调用触发 5s 超时）：

- **默认自动发现（Web 只读目录）**：未配置 `PS_DEVTOOLS_SERVICE_INVENTORY_JSON` 时，管理端自动按服务分组展示机器上全部受管 Supervisor 进程（如 `psl-be-partystar`、`psl-be-room`、`oversea-server`、`ps-service`、`pss-item`、`ps-devtools-mcp` 及其他受管进程组），并自动关联已批准的同名进程日志源；若需关闭直连批量发现并强制回退至旧三服务脚本查询，可显式设置 `PS_DEVTOOLS_SUPERVISOR_STATUS=0`。
- **自定义目录覆盖（可选）**：可在启用管理控制台的 HTTP 进程私有环境中设置 `PS_DEVTOOLS_SERVICE_INVENTORY_JSON` 与 `PS_DEVTOOLS_SUPERVISOR_STATUS=1`，自定义 Web 状态页的服务目录与 `expected_stopped` 预期停止名单，例如 `[{"service":"demo","exact":["demo.http"],"prefixes":["demo.cmd."],"expected_stopped":["demo.cmd.worker"],"log_sources":[]}]`。规则按完整 Supervisor 名称匹配，前缀采用以点结尾的字面量；重复服务或重叠规则会使启动失败；日志映射只接受已批准的日志源名。无论自动发现或自定义目录，均仅供 Web 只读状态与监控目标展示使用，**不会放宽 MCP 或网页端的进程重启与发布白名单**。

`deploy-server.sh` 的 `status` 分支在多进程（`>4`）查询时同样优先单次执行 `supervisorctl status` 并在 `awk` 内过滤目标进程，单项缺失输出 `UNKNOWN`。

## 控制台指标采集

在启用管理控制台的 HTTP 进程私有环境中设置 `PS_DEVTOOLS_MONITOR=1`，即可由同一个后台采集器向 `api/monitor/snapshot` 和 `api/monitor/history` 提供数据。Linux 进程指标需要 Supervisor 运行时长与 procfs 启动时间吻合。网卡或整块设备速率通过 `PS_DEVTOOLS_MONITOR_INTERFACES` 和 `PS_DEVTOOLS_MONITOR_BLOCK_DEVICES` 单独批准，值为以逗号分隔的设备名。缺省速率为空。历史存于内存，实例重启后从新样本开始。移除采集开关即可停用采集。
