# ADR-0002: Berth — Tailscale-only deployment dashboard in Go with git polling

- **Status:** Accepted (supersedes [ADR-0001](./adr-0001-push-to-deploy-agent-in-go.md))
- **Date:** 2026-12-21
- **Deciders:** Project author

## Context

Since ADR-0001, the server setup and requirements became concrete:

- The DigitalOcean droplet (1 vCPU / 1 GB RAM) runs **Nginx 1.24** on the host, serving:
  - `example.com` (`user/portfolio`, pure static HTML/assets — no Docker)
  - `files.example.com` & `files-admin.example.com` (`user/files`, Docker Compose, Go multi-stage build)
  - An API app (`user/api`, private repo, Docker Compose, Bun + React build)
- Instead of blind push-to-deploy webhooks and replacing Nginx with Caddy, the goal is a **single lightweight web UI** to:
  1. Show when any tracked repo is out of sync with GitHub.
  2. Trigger a one-click **Publish** (pull → rebuild/restart) with live build logs.
  3. Show dual-signal health (Docker container state + HTTP endpoint checks).
  4. Automatically prune dangling Docker images and bound BuildKit cache so disk does not fill up.
  5. Keep Nginx untouched on the host and expose the dashboard **only over Tailscale**.
  6. Minimize CPU and RAM usage on the 1 GB droplet.

## Decision

Build **Berth**, a single zero-dependency Go binary running as a host `systemd` service bound to `127.0.0.1:9090` and exposed privately via `tailscale serve`.

1. **Zero-dependency Go + embedded vanilla UI (`embed.FS`):** ~10–15 MB RSS, instant startup, static cross-compiled binary (`CGO_ENABLED=0 GOOS=linux GOARCH=amd64`).
2. **Host `systemd` service (not containerized):** Directly manages both static Nginx directories and Docker Compose stacks in place, preserving Compose project names and named volumes (`files_data`, `api-data`) with zero Docker-in-Docker path-mapping complexity.
3. **Sequential `git ls-remote` polling + conditional `git fetch`:** Works completely privately over Tailscale with zero public ports or webhook endpoints. Only fetches packfiles when the remote commit SHA actually changes.
4. **Two deploy adapters:** `static` (`git pull --ff-only` + optional build command) and `compose` (`git pull --ff-only` → `docker compose config --quiet` → `docker compose build` → `docker compose up -d --no-build`).
5. **1 GB droplet safety:** Global single-deploy mutex (never run concurrent builds), `nice -n 10` on Linux builds, RAM/swap visibility in UI, post-deploy verification with automatic crash-log tailing, and automatic `docker image prune -f` + bounded `docker builder prune`.

## Consequences

- **Positive:** Zero public attack surface (Tailscale-only), minimal RAM/CPU overhead, works cleanly with existing Nginx and both static + Compose apps, full visibility into pending commits and build logs.
- **Negative:** Out-of-sync notifications arrive on the polling interval (default 3 minutes) unless the user clicks **Check Now**. Heavy Docker builds on 1 GB RAM still require swap space (2 GB recommended).
- **Revisit if:** On-server Docker builds repeatedly OOM even with 2 GB swap — in that case, swap the `compose` build step to pull prebuilt images from GHCR.
