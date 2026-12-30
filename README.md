# Berth

A tiny, zero-dependency Go deployment dashboard for a 1 GB VPS running Nginx + Docker Compose, exposed privately over Tailscale.

## What it does

- **Out-of-sync detection:** Sequentially polls tracked Git repos using cheap `git ls-remote` checks, only running `git fetch` when the remote branch moves, and shows the exact pending commits waiting to be published.
- **One-click Publish with live SSE logs:** Supports both `static` sites (Nginx-served folders like `portfolio`) and `compose` stacks (`files`, `api`), under a global single-deploy lock so builds never collide on a 1 GB droplet.
- **Dual-signal health monitoring:** Combines Docker container status (`docker compose ps`) with live HTTP checks (status code + latency) for every configured endpoint.
- **Automatic Docker cleanup:** Prunes dangling Docker images and runs `docker builder prune` after deploys, on a schedule, or on demand. The build-cache retention defaults to 2 GB and can be set with `cleanup.builder_keep_storage` in `config.json`.
- **Tailscale-only security:** Binds to `127.0.0.1:9090` by default and runs behind `tailscale serve` with zero public ports and zero Nginx changes.
- **Secrets stay out of the logs:** Berth does not show or save raw Compose errors or app logs, because they can contain values from `.env`. It shows the command to read them on the server. Build output is saved, so do not print secrets in a build script.

## Set a project’s deploy timeout

Each project shows its **Timeout** on the dashboard. Click **Edit** on the project, set **Deploy timeout (minutes)**, and save. The setting takes effect on the next deploy and covers fetching code, building, starting the app, and checking its health. Leave the field blank to use the 20-minute default.

In `config.json`, set `deploy_timeout_minutes` on the project’s entry under `apps`. Omit the setting or use `0` for the default. Restart Berth to apply edits made directly to the file.

To update the Docker build-cache retention on an existing install, set `cleanup.builder_keep_storage` to `"2GB"` in `config.json` and restart Berth.

## Edit env variables

Click **Env** on a Compose project to edit its `.env` file. Save the file, then click **Redeploy**, because the running app keeps the old values until then.

- Berth edits only the `.env` file in the main project folder, and only if Git ignores it.
- Berth has no login. Each person who can open Berth can read and change these values.
- If a value contains `$` or `#`, put it in single quotes.
- You cannot change `COMPOSE_` and `DOCKER_` settings here, because they control Docker itself.
- Berth does not keep a copy of the old file.
- If `compose.yaml` mounts `.env` as a file into a container, restart that container on the server after you save.

A deploy never replaces your private files. If a new commit adds a `.env` file, or a file that Git ignores and that is already on the server, the deploy stops.

## Open Berth with a different name

Berth opens only on `localhost`, an IP address or a `.ts.net` name. To use a different name, add it to the config file and restart Berth:

```json
"allowed_hosts": ["berth.home"]
```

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

- Berth can see projects in `/home`, `/srv`, `/opt` and `/var/www`. To add another folder, make a `compose.override.yaml` file (git ignores it) and run `docker compose up -d` again:

  ```yaml
  services:
    berth:
      volumes:
        - /data/apps:/data/apps
  ```

  Always use the same path on both sides, so compose bind mounts keep working.
- The container uses the host Docker socket, so it has root access to the host. Do not open port 9090 to the internet.
- For private GitHub repos, run `gh auth login` on the server as your normal user. Berth uses the same login from your home folder (it must be in `/home`).
- Run `docker compose` as your normal user, not with `sudo`. With `sudo`, Berth gets the wrong home folder and cannot find your `gh` login.
- Berth does not use your own `docker login`. For private images, run `docker compose exec berth docker login`.
- Config and deploy history are kept in the `berth-data` volume.

### Update Berth with Berth

Add the Berth folder as a project, with `http://127.0.0.1:9090/healthz` as the health URL. Then push your changes and click **Redeploy**.

Berth stops for a few seconds while a helper container replaces it. Do not set `hostname` or `network_mode: host` for Berth, because it finds its own container by the default hostname.

If the new version does not start, go back to a good version on the server:

```sh
cd <berth-folder>
git checkout <last-good-commit>
docker compose up -d --build
```

Then push a fix to `main`, run `git checkout main` on the server, and click **Redeploy**. Berth only deploys from the configured branch.

## Build for Linux VPS

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dist/berth-linux-amd64 .
```

See [deploy/README.md](./deploy/README.md) for droplet setup (2 GB swap, `systemd`, Git deploy keys, and `tailscale serve`).
