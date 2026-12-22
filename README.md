# Berth

A tiny, zero-dependency Go deployment dashboard for a 1 GB VPS running Nginx + Docker Compose, exposed privately over Tailscale.

## What it does

- **Out-of-sync detection:** Sequentially polls tracked Git repos using cheap `git ls-remote` checks, only running `git fetch` when the remote branch moves, and shows the exact pending commits waiting to be published.
- **One-click Publish with live SSE logs:** Supports both `static` sites (Nginx-served folders like `portfolio`) and `compose` stacks (`files`, `api`), under a global single-deploy lock so builds never collide on a 1 GB droplet.
- **Dual-signal health monitoring:** Combines Docker container status (`docker compose ps`) with live HTTP checks (status code + latency) for every configured endpoint.
- **Automatic Docker cleanup:** Runs safe dangling-image pruning (`docker image prune -f`) and bounded BuildKit cache pruning (`docker builder prune -f --keep-storage=512MB`) after deploys, on a schedule, or on demand.
- **Tailscale-only security:** Binds to `127.0.0.1:9090` by default and runs behind `tailscale serve` with zero public ports and zero Nginx changes.

## Quick start (local)

```sh
cp config.example.json config.json
# edit config.json with your local/server paths
go run . -config config.json
```

Open `http://127.0.0.1:9090`.

## Build for Linux VPS

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dist/berth-linux-amd64 .
```

See [deploy/README.md](./deploy/README.md) for droplet setup (2 GB swap, `systemd`, Git deploy keys, and `tailscale serve`).
