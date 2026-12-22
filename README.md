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

## Run with Docker (server)

```sh
git clone https://github.com/kelpikz/berth.git
cd berth
docker compose up -d --build
```

Open `http://127.0.0.1:9090` on the server, or use `tailscale serve 9090` to open it from your other devices.

- Berth sees only `/srv` and `/var/www`. If your projects are in another folder, put it in a `.env` file next to `compose.yaml` and run `docker compose up -d` again:

  ```sh
  echo "PROJECTS_DIR=$HOME/Projects" > .env
  ```

  The folder is mounted at the same path in the container, so compose bind mounts keep working.
- The container uses the host Docker socket, so it has root access to the host. Do not open port 9090 to the internet.
- For private repos, add an SSH key or a credential helper inside the container.
- Config and deploy history are kept in the `berth-data` volume.

## Build for Linux VPS

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dist/berth-linux-amd64 .
```

See [deploy/README.md](./deploy/README.md) for droplet setup (2 GB swap, `systemd`, Git deploy keys, and `tailscale serve`).
