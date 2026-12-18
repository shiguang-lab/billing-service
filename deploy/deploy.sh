#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
remote_host="${DEPLOY_HOST:-ugreen-nas}"
deploy_dir="${BILLING_DEPLOY_DIR:-/volume1/docker/shiguang-deploy/billing-service}"
image_tag="${BILLING_IMAGE_TAG:-latest}"

echo "[billing-service] deploying tag=$image_tag to $remote_host:$deploy_dir"
ssh "$remote_host" "mkdir -p '$deploy_dir'"
scp -O "$script_dir/docker-compose.nas.yml" "$remote_host:$deploy_dir/docker-compose.nas.yml"
scp -O "$script_dir/billing.env.example" "$remote_host:$deploy_dir/billing.env.example"

ssh "$remote_host" "set -eu
  cd '$deploy_dir'
  if [ ! -f billing.env ]; then
    cp billing.env.example billing.env
  fi
  sed -i '/^BILLING_IMAGE_TAG=/d' billing.env
  echo 'BILLING_IMAGE_TAG=$image_tag' >> billing.env
  docker compose --env-file billing.env -f docker-compose.nas.yml pull billing-service
  docker compose --env-file billing.env -f docker-compose.nas.yml up -d --remove-orphans billing-service
  docker compose --env-file billing.env -f docker-compose.nas.yml ps
"
