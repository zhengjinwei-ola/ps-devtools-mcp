-- 控制台 MySQL 8 独立权限，非业务库；一次性，不自动执行。时间统一 UTC。
CREATE TABLE ps_devtools_lab_bot (
 uid BIGINT UNSIGNED PRIMARY KEY, account_key BINARY(32) NOT NULL UNIQUE,
 alias VARCHAR(48) NULL UNIQUE, tags JSON NOT NULL, note VARCHAR(160) NOT NULL,
 lease_run CHAR(36) NULL, revision BIGINT UNSIGNED NOT NULL DEFAULT 1, KEY idx_lease(lease_run)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
CREATE TABLE ps_devtools_lab_run (
 run_id CHAR(36) PRIMARY KEY, create_key CHAR(36) NOT NULL UNIQUE, title VARCHAR(80) NOT NULL,
 actors JSON NOT NULL, status VARCHAR(16) NOT NULL, budget SMALLINT UNSIGNED NOT NULL,
 created_at DATETIME(6) NOT NULL, touched_at DATETIME(6) NOT NULL, KEY idx_state(status,touched_at), KEY idx_page(created_at,run_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
CREATE TABLE ps_devtools_lab_step (
 run_id CHAR(36) NOT NULL, seq INT UNSIGNED NOT NULL, op_id CHAR(36) NOT NULL,
 uid BIGINT UNSIGNED NULL, kind VARCHAR(24) NOT NULL, outcome VARCHAR(24) NOT NULL,
 started_at DATETIME(6) NOT NULL, elapsed_ms INT UNSIGNED NULL, evidence JSON NOT NULL,
 PRIMARY KEY(run_id,seq), UNIQUE KEY uk_op(run_id,op_id), KEY idx_time(started_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
-- actors 保存历史 UID/角色名；lease_run 仅当前占用。次数按 kind=app 统计，不另存 used。
-- evidence 只收 04 中字段；控制操作追加事件。按 Run 锁下分配 seq；清理先删步骤后删任务，同事务。
-- 迁移身份与运行身份分离。仅授上述表所需 DML，不授 DDL，检查通用查询身份不可读取。回读 SHOW CREATE TABLE 核对三表与唯一键。
