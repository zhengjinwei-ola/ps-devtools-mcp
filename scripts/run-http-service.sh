#!/bin/sh
set -eu

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
install_root=$(CDPATH= cd -- "$script_dir/.." && pwd)
env_file=${PS_MCP_ENV_FILE:-"$install_root/configs/service.env"}

if [ ! -r "$env_file" ]; then
	echo "PSL DevTools MCP environment file is not readable: $env_file" >&2
	exit 78
fi

# Keep secrets out of process arguments and Supervisor configuration. The
# deployment must restrict this file to the service account.
set -a
. "$env_file"
set +a

admin_file="$install_root/configs/admin-console.json"
if [ -z "${PS_DEVTOOLS_ADMIN_CONFIG:-}" ] && { [ -e "$admin_file" ] || [ -L "$admin_file" ]; }; then
	PS_DEVTOOLS_ADMIN_CONFIG=$admin_file
	export PS_DEVTOOLS_ADMIN_CONFIG
fi

exec "$install_root/bin/ps-devtools-mcp" --transport=http
