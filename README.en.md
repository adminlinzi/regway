# regway

A container image pull-through proxy deployed on an **overseas cloud host**, so that **servers in mainland China** can pull images from Docker Hub, Kubernetes, GitHub, Quay and other overseas registries at high speed — without a proxy/VPN.

## Highlights

- Pull origin images via `docker pull <EIP>:8080/mysql:8.0` from China.
- Or set `registry-mirrors: ["http://<EIP>:8080"]` in `daemon.json` so `docker pull mysql:8.0` is accelerated automatically.
- K8s nodes accelerate via containerd `hosts.toml`.
- Supports Docker Hub, registry.k8s.io, k8s.gcr.io, gcr.io, ghcr.io, quay.io, mcr.microsoft.com, public.ecr.aws, and custom upstreams.
- Built-in token auth termination (the proxy authenticates to upstreams on behalf of the client), local disk cache with LRU eviction, optional IP allowlist, HTTP/HTTPS.
- GitHub Actions builds multi-arch images to GHCR, attaches binaries, and generates release notes on `v*` tags.

## Quick start (overseas host)

```bash
git clone https://github.com/<your-org>/regway.git
cd regway
cp config.example.yaml config.yaml
docker compose up -d
curl http://localhost:8080/healthz   # -> ok
```

## Use from China

```bash
# Option A: explicit registry prefix
docker pull <EIP>:8080/mysql:8.0

# Option B: daemon.json mirror (HTTP needs insecure-registries)
{
  "registry-mirrors": ["http://<EIP>:8080"]
}
```

K8s / containerd (`/etc/containerd/certs.d/docker.io/hosts.toml`):

```toml
server = "https://registry-1.docker.io"
[host."http://<EIP>:8080"]
  capabilities = ["pull"]
```

## Configuration

See [docs/configuration.md](docs/configuration.md). Sensitive values (Docker Hub credentials) are injected via environment variables, not written to YAML.

## License

[MIT](LICENSE)
