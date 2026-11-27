# 004 测试机统一部署命令

`deploy-server.sh` 是 PSL 旧服务在 004 测试机上的统一部署入口。服务白名单和少量历史兼容规则直接维护在脚本中，不需要为每个服务额外创建 YAML。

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
