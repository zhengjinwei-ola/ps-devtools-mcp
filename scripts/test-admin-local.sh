#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

# Resolve Docker's local Unix socket before issuing any daemon request.
endpoint=$(docker context inspect "$(docker context show)" --format '{{.Endpoints.docker.Host}}')
case "$endpoint" in
  unix:///*) ;;
  *) echo 'A local Unix Docker endpoint is required' >&2; exit 1 ;;
esac
unset DOCKER_CONTEXT DOCKER_HOST
docker_local() { docker --host "$endpoint" "$@"; }
docker_local image inspect mysql:8.0 --format '{{.Id}}'

work=$(mktemp -d /tmp/psdt.XXXXXX)
container=
cleanup() {
  if [[ -n "$container" ]]; then docker_local rm -f -v "$container" >/dev/null; fi
  rm -rf "$work"
}
trap cleanup EXIT
container=$(docker_local run -d --pull=never -p 127.0.0.1::3306 \
  -e MYSQL_ROOT_PASSWORD=fixture-root -e MYSQL_ROOT_HOST=% mysql:8.0)
mysql_root() {
  docker_local exec -i -e MYSQL_PWD=fixture-root "$container" mysql --protocol=tcp -h127.0.0.1 -uroot "$@"
}
for ((attempt=0; attempt<90; attempt++)); do
  if mysql_root -e 'SELECT 1' >/dev/null 2>&1; then break; fi
  sleep 1
done
mysql_root <<'SQL'
CREATE DATABASE config;
CREATE USER 'fixture_migrator'@'localhost' IDENTIFIED BY 'fixture-migrator';
GRANT ALL PRIVILEGES ON config.* TO 'fixture_migrator'@'localhost';
SQL
mysql_migrator() {
  docker_local exec -i -e MYSQL_PWD=fixture-migrator "$container" mysql -ufixture_migrator "$@"
}
mysql_migrator < migrations/001_init_ps_devtools.sql
mysql_migrator < migrations/001_init_ps_devtools.sql
mysql_migrator config <<'SQL'
INSERT INTO ps_devtools_config_versions (query_max_rows, created_at)
VALUES (23, UTC_TIMESTAMP(6));
SQL
mysql_migrator < migrations/002_extend_config_ps_devtools.sql
mysql_root <<'SQL'
CREATE DATABASE ps_devtools_local_fixture;
CREATE TABLE ps_devtools_local_fixture.marker (id INT PRIMARY KEY);
INSERT INTO ps_devtools_local_fixture.marker VALUES (1);
CREATE DATABASE xianshi;
CREATE TABLE xianshi.fixture_data (id INT PRIMARY KEY);
INSERT INTO xianshi.fixture_data VALUES (1), (2);
CREATE TABLE config.fixture_data (id INT PRIMARY KEY);
CREATE USER 'fixture_reader'@'%' IDENTIFIED BY 'fixture-reader';
GRANT SELECT ON xianshi.* TO 'fixture_reader'@'%';
GRANT SELECT ON config.fixture_data TO 'fixture_reader'@'%';
CREATE USER 'ps_devtools_app'@'%' IDENTIFIED BY 'fixture-app';
GRANT SELECT, INSERT ON config.ps_devtools_config_versions TO 'ps_devtools_app'@'%';
GRANT SELECT, UPDATE (version_id) ON config.ps_devtools_config_current TO 'ps_devtools_app'@'%';
GRANT SELECT, INSERT ON config.ps_devtools_admin_audit TO 'ps_devtools_app'@'%';
GRANT SELECT, INSERT ON config.ps_devtools_ops_audit TO 'ps_devtools_app'@'%';
GRANT SELECT, INSERT, DELETE ON config.ps_devtools_mcp_calls TO 'ps_devtools_app'@'%';
SQL
binding=$(docker_local port "$container" 3306/tcp)
[[ "$binding" =~ ^127\.0\.0\.1:([0-9]+)$ ]]
export PS_DEVTOOLS_LOCAL_MYSQL_APP_DSN="ps_devtools_app:fixture-app@tcp($binding)/config?parseTime=true&loc=UTC"
export PS_DEVTOOLS_LOCAL_MYSQL_ROOT_DSN="root:fixture-root@tcp($binding)/config?parseTime=true&loc=UTC"
export GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local
go_bin=${PS_DEVTOOLS_LOCAL_GO:-go}
"$go_bin" test -mod=readonly -count=1 -v ./internal/adminstore -run '^TestLocalMySQLAdminStore$'
"$go_bin" test -mod=readonly -count=1 -v ./internal/adminconsole -run '^TestAdminOperations$'
"$go_bin" test -mod=readonly -count=1 -v \
  ./internal/testredis ./internal/redisinspect ./internal/testapi ./internal/testbot \
  -run 'Test(ServiceApplies|InspectApplies|RunEnrollmentUsesRuntime|CandidatePreflightUsesRuntime)'
"$go_bin" build -mod=readonly -o "$work/server" ./cmd/ps-devtools-mcp
PS_DEVTOOLS_LOCAL_BINARY="$work/server" "$go_bin" test -mod=readonly -count=1 -v \
  ./cmd/ps-devtools-mcp -run '^TestLocalAdminMCP$'
