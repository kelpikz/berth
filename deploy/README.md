# Deploying Berth on Your DigitalOcean Droplet

Berth is a single static Go binary (~10–15 MB RAM) that runs as a host `systemd` service, bound strictly to `127.0.0.1:9090` and exposed privately over **Tailscale**. Your existing **Nginx** setup stays completely untouched, and you add/edit projects directly from the web UI using the built-in folder explorer.

---

## 1. Check Swap (Important on a 1 GB Droplet)

Check swap space:

```sh
free -h
```

If `Swap` shows `0B`, add a 2 GB swapfile once (skip if you already have 2 GB swap):

```sh
sudo fallocate -l 2G /swapfile
sudo chmod 600 /swapfile
sudo mkswap /swapfile
sudo swapon /swapfile
echo '/swapfile none swap sw 0 0' | sudo tee -a /etc/fstab
echo 'vm.swappiness=10' | sudo tee /etc/sysctl.d/99-berth-swap.conf
sudo sysctl --system
```

---

## 2. Copy the Binary & Service to Your Droplet

If you need to rebuild the Linux binary on Windows:

```powershell
$env:CGO_ENABLED="0"; $env:GOOS="linux"; $env:GOARCH="amd64"
go build -trimpath -ldflags="-s -w" -o dist/berth-linux-amd64 .
```

Copy the binary and systemd unit to your droplet:

```sh
scp dist/berth-linux-amd64 droplet:/tmp/berth
scp deploy/berth.service droplet:/tmp/berth.service
```

---

## 3. Install & Start on the Droplet (Zero Manual Config Needed)

SSH into your droplet:

```sh
sudo install -m 0755 /tmp/berth /usr/local/bin/berth
sudo mkdir -p /etc/berth /var/lib/berth
sudo cp /tmp/berth.service /etc/systemd/system/berth.service
```

If your cloned repos and SSH keys belong to a non-root user (recommended), edit `User=`, `Group=`, and `Environment=HOME=...` in `/etc/systemd/system/berth.service` (and ensure that user owns `/etc/berth` and `/var/lib/berth` and is in the `docker` group).

Then enable and start Berth:

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now berth
sudo systemctl status berth
curl http://127.0.0.1:9090/healthz   # should print "ok"
```

On first boot, Berth automatically creates `/etc/berth/config.json` with an empty app list.

---

## 4. Expose Privately Over Tailscale (HTTPS, Zero Public Ports)

```sh
sudo tailscale serve --bg http://127.0.0.1:9090
```

Open your private `https://<droplet>.<your-tailnet>.ts.net` URL on your laptop or phone, click **`+ Add Project`**, browse to your cloned folders (`portfolio`, `files`, `api`), confirm the auto-detected settings, paste your health URLs, and save.

---

## 5. Private Repos (Later, When Needed)

Berth runs `git ls-remote` and `git pull --ff-only` with `GIT_TERMINAL_PROMPT=0`. For private repos like `api`, make sure `git ls-remote origin refs/heads/main` succeeds without prompting for a password under the same Linux user that runs `berth.service` (using a read-only GitHub Deploy Key or fine-grained PAT).
