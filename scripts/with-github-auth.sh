#!/bin/sh
set -eu

gh_pat_file="${GH_PAT_FILE:-/run/secrets/GH_PAT}"
if [ -f "$gh_pat_file" ]; then
    GH_PAT=$(cat "$gh_pat_file")
    export GH_PAT
fi

if [ -n "${GH_PAT:-}" ]; then
    export GIT_CONFIG_COUNT=2
    export GIT_CONFIG_KEY_0=credential.helper GIT_CONFIG_VALUE_0=
    export GIT_CONFIG_KEY_1=credential.https://github.com.helper
    # Git expands these variables when it invokes the helper.
    # shellcheck disable=SC2016
    export GIT_CONFIG_VALUE_1='!f() { if [ "$1" = get ]; then printf "%s\n" "username=x-access-token" "password=$GH_PAT"; fi; }; f'
fi

exec "$@"
