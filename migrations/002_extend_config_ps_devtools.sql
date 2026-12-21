-- 仅在 PartyStar 测试 MySQL 8.0 的 config 库执行（二期增量迁移）。
-- 注意：MySQL 8.0 的 ALTER TABLE ADD COLUMN 不支持 IF NOT EXISTS，本脚本为一次性增量迁移，请勿重复执行 ALTER 语句。
USE `config`;

-- 1. 扩展配置版本表：保留既有 query_max_rows 列与约束，新增 settings_json 承载二期扩展热更项；
--    存量首版记录 settings_json 为 NULL，读取与回滚时自动按启动基线补齐默认值。
ALTER TABLE `ps_devtools_config_versions`
  ADD COLUMN `settings_json` JSON DEFAULT NULL AFTER `query_max_rows`;

-- 2. 新增运维动作审计表：记录管理员在控制台发起的进程重启与云效 Flow 部署触发。
--    独立于 ps_devtools_admin_audit（后者强外键关联配置版本事务），不破坏既有外键与字段语义。
CREATE TABLE IF NOT EXISTS `ps_devtools_ops_audit` (
  `id` BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  `actor` VARCHAR(128) NOT NULL,
  `action` VARCHAR(32) NOT NULL,
  `service` VARCHAR(64) NOT NULL,
  `targets_json` JSON NOT NULL,
  `outcome` VARCHAR(24) NOT NULL,
  `detail` VARCHAR(512) NOT NULL DEFAULT '',
  `created_at` DATETIME(6) NOT NULL,
  PRIMARY KEY (`id`),
  KEY `idx_ops_audit_time` (`created_at`, `id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

-- 核验：确认 settings_json 列与 ps_devtools_ops_audit 表已就绪。
SHOW COLUMNS FROM `config`.`ps_devtools_config_versions` LIKE 'settings_json';
SHOW TABLES FROM `config` LIKE 'ps_devtools_ops_audit';
