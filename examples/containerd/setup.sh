#!/usr/bin/env bash
# 为各主流上游一次性生成 containerd hosts.toml，
# 把镜像拉取请求指向 regway（K8s 节点加速）。
#
# 用法:
#   ./setup.sh <代理地址>
#   其中 <代理地址> 形如 http://<EIP>:8080
#
# 执行后会在 /etc/containerd/certs.d/<registry>/hosts.toml 写入镜像配置，
# 必要时重启 containerd: systemctl restart containerd
set -euo pipefail

PROXY="${1:-http://127.0.0.1:8080}"
BASE="/etc/containerd/certs.d"

# name -> 上游官方 API server
declare -A SERVERS=(
  ["docker.io"]="https://registry-1.docker.io"
  ["k8s.gcr.io"]="https://registry.k8s.io"
  ["registry.k8s.io"]="https://registry.k8s.io"
  ["gcr.io"]="https://gcr.io"
  ["ghcr.io"]="https://ghcr.io"
  ["quay.io"]="https://quay.io"
  ["mcr.microsoft.com"]="https://mcr.microsoft.com"
  ["public.ecr.aws"]="https://public.ecr.aws"
)

for name in "${!SERVERS[@]}"; do
  dir="$BASE/$name"
  mkdir -p "$dir"
  cat > "$dir/hosts.toml" <<EOF
server = "${SERVERS[$name]}"
[host."$PROXY"]
  capabilities = ["pull"]
EOF
  echo "wrote $dir/hosts.toml"
done

echo "done. 必要时重启 containerd: systemctl restart containerd"
