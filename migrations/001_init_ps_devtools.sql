-- 仅在 PartyStar 测试 MySQL 8.0 的 config 库执行；无 CREATE DATABASE。
USE `config`;

CREATE TABLE IF NOT EXISTS `ps_devtools_config_versions` (
  `id` BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  `query_max_rows` SMALLINT UNSIGNED NOT NULL,
  `rollback_from` BIGINT UNSIGNED DEFAULT NULL,
  `created_at` DATETIME(6) NOT NULL,
  PRIMARY KEY (`id`),
  CONSTRAINT `ps_devtools_chk_config_max_rows` CHECK (`query_max_rows` BETWEEN 1 AND 500),
  CONSTRAINT `ps_devtools_fk_config_rollback` FOREIGN KEY (`rollback_from`) REFERENCES `ps_devtools_config_versions` (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS `ps_devtools_config_current` (
  `id` TINYINT UNSIGNED NOT NULL,
  `version_id` BIGINT UNSIGNED DEFAULT NULL,
  PRIMARY KEY (`id`),
  CONSTRAINT `ps_devtools_chk_config_singleton` CHECK (`id` = 1),
  CONSTRAINT `ps_devtools_fk_config_current` FOREIGN KEY (`version_id`) REFERENCES `ps_devtools_config_versions` (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

INSERT INTO `ps_devtools_config_current` (`id`, `version_id`) VALUES (1, NULL)
ON DUPLICATE KEY UPDATE `id` = 1;

CREATE TABLE IF NOT EXISTS `ps_devtools_admin_audit` (
  `id` BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  `actor` VARCHAR(128) NOT NULL,
  `action` VARCHAR(16) NOT NULL,
  `previous_version` BIGINT UNSIGNED DEFAULT NULL,
  `version_id` BIGINT UNSIGNED NOT NULL,
  `created_at` DATETIME(6) NOT NULL,
  PRIMARY KEY (`id`),
  CONSTRAINT `ps_devtools_fk_admin_audit_previous` FOREIGN KEY (`previous_version`) REFERENCES `ps_devtools_config_versions` (`id`),
  CONSTRAINT `ps_devtools_fk_admin_audit_version` FOREIGN KEY (`version_id`) REFERENCES `ps_devtools_config_versions` (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS `ps_devtools_mcp_calls` (
  `id` BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  `request_id` CHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  `tool` VARCHAR(96) NOT NULL,
  `actor` VARCHAR(128) NOT NULL,
  `started_at` DATETIME(6) NOT NULL,
  `duration_ms` INT UNSIGNED NOT NULL,
  `outcome` VARCHAR(24) NOT NULL,
  `config_version` BIGINT UNSIGNED DEFAULT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `uk_mcp_call_request` (`request_id`),
  KEY `idx_mcp_calls_time` (`started_at`, `id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

-- 检查：新库应列出四张表；首次执行 version_id 为 NULL，表示继续使用启动基线。
SHOW TABLES FROM `config` WHERE LEFT(`Tables_in_config`, 12) = 'ps_devtools_';
SELECT `id`, `version_id` FROM `config`.`ps_devtools_config_current` WHERE `id` = 1;
