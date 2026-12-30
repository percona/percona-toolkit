#!/bin/bash

set -e
set -x

images=(
    "mongo:4.4"
    "mongo:6.0"
    "mongo:7.0"
    "mongo:8.0"
    "mongo:9.0"
)

cd "$(dirname "$0")"
export RUN_AS="$(id -u):$(id -g)"

for image in "${images[@]}"
do
    export MONGO_IMAGE=${image}
    docker compose down -v
    docker compose run --rm mongosh
    docker compose down -v
done
