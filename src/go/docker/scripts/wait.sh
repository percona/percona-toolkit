#!/bin/bash

PATH="$(cd "$(dirname "$0")/../bin" && pwd):$PATH"

wait_for() {
    local port=$1 check=$2 deadline=$((SECONDS + 300))
    until MONGOSH_TIMEOUT=30 mongosh --port "$port" --quiet --eval "quit(($check) ? 0 : 1)" &>/dev/null; do
        if [ $SECONDS -ge $deadline ]; then
            echo "MongoDB on port $port is not ready: $check" >&2
            exit 1
        fi
        sleep 2
    done
}

wait_for "${TEST_MONGODB_S1_PRIMARY_PORT:-17001}" 'db.hello().isWritablePrimary'
wait_for "${TEST_MONGODB_MONGOS_PORT:-17000}" 'db.adminCommand({listShards: 1}).shards.length == 2'
wait_for "${TEST_MONGODB_MONGOS_PORT:-17000}" 'db.getSiblingDB("config").mongos.countDocuments({up: {$gt: 0}}) > 0'
wait_for "${TEST_MONGODB_STANDALONE_PORT:-27017}" 'db.runCommand({ping: 1}).ok'
