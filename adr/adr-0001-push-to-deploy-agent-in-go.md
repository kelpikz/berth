# ADR-0001: Push-to-deploy agent in Go, builds on the server

- **Status:** Accepted
- **Date:** 2026-10-03
- **Deciders:** Project author

## Context

The author wants a small self-hosted deployment platform for personal projects. A `git push` to GitHub must deploy a Docker Compose app to `<app>.example.com` on a VPS. Nobody logs in to the server for a deploy.

Decision drivers:
- **Learning is the main goal.** The author wants to understand hosting and deployment. A ready tool (Coolify, Dokploy, CapRover, Dokku, Kamal) is not the goal.
- **Small server.** DigitalOcean droplet, 1 vCPU, 1 GB RAM. It already serves the portfolio site.
- **Private repos.** Some repos will be private.
- **Simple app contract.** An app is deployable if it has a `docker-compose.yml`.
- **One database per app** (Postgres, Mongo, and so on), inside that app's compose file.
- **Single user now.** It can become open source later.

Load-bearing assumptions:
- Only a few small apps (2–4) run at the same time on 1 GB.
- Builds on the server fit in RAM when there is swap.

## Decision

A Go agent runs on the VPS as a systemd service.

1. GitHub sends a push webhook to `deploy.example.com`.
2. The agent checks the webhook HMAC signature.
3. The agent clones or pulls the repo. For private repos, it uses a read-only deploy key for each repo.
4. The agent checks that `docker-compose.yml` exists.
5. The agent runs `docker compose up -d --build` on the server.
6. A reverse proxy (Caddy) routes `<app>.example.com` to the app's public service over a shared Docker network, with automatic HTTPS.

The portfolio moves behind the same proxy.

## Alternatives considered

### Build in GitHub Actions, push the image to a registry, the server pulls it
- **Why rejected:** it moves the most interesting work away from the author's own tool, and private repos use up Actions minutes. It is the safer choice for 1 GB RAM. It stays the first fallback if builds crash the server.

### Build locally, push the build to the server
- **Why rejected:** it needs an upload endpoint, and the server would run whatever artifact arrives. Note: this is safe when the uploads are authenticated (for example, signed images through a registry). It was rejected for this project, not in general.

### GitHub Action SSHes in and runs a script
- **Why rejected:** it is simple, but there is almost no tool to build, so the author learns less.

### Install Coolify or Dokploy
- **Why rejected:** this fails the learning goal. It is still a good reference to read.

### Bun + TypeScript for the agent
- **Why rejected:** The author chose Go to learn it. Go also gives one small binary, low RAM use and an easy install for open-source users.

## Consequences

- **Positive:** The author builds and understands each part: webhooks, git, Docker, proxy, DNS and TLS. There are no outside services in the deploy path.
- **Negative:** builds on a 1 GB server are slow and can cause out-of-memory crashes. The webhook endpoint is public, so signature checks are required. Each app's compose file must not use the same host ports as other apps.
- **Reversibility:** high. The "build" step is one function in the agent. Changing it to "pull image" later is a contained change. Moving to a bigger server means installing the agent again and changing one DNS record.
- **Revisit if:** builds kill running apps (out-of-memory), more than ~4 apps are needed, or other people start to use the tool.
