# cash.emachado.ai — tag-driven automatic deploys

This fork's production droplet updates itself when a `vX.Y.Z` tag is pushed.
These files are the droplet's copies; `deploy/production/` describes upstream's
different layout (nginx, a git checkout under `/opt/CashFlux`) and is not used here.

## Releasing

```sh
tools/release.sh 1.20.0          # on a clean main that matches origin/main
git push origin main v1.20.0     # or pass --push to the script
```

`tools/release.sh` sets `internal/version/version.go`, turns the CHANGELOG's
Unreleased section into `[1.20.0] - <date>`, adds a DEVLOG entry, commits
`chore: release v1.20.0` and creates the annotated tag. Pushing the tag starts
the chain:

1. `.github/workflows/release.yml` builds `Dockerfile.server` for linux/amd64 and
   pushes `ghcr.io/emachado9202/cashflux:v1.20.0` plus a `sha-` tag. It refuses a
   tag that disagrees with `version.go`.
2. It POSTs `CASHFLUX_DEPLOY_HOOK_URL` (repository variable,
   `https://cash.emachado.ai/internal/deploy-hook`) with the
   `CASHFLUX_DEPLOY_HOOK_SECRET` secret in `X-Cashflux-Deploy-Token`. No tag or
   command travels with it.
3. Caddy forwards `/internal/deploy-hook` to `cashflux-deploy-hook.service`
   (`webhook`, user `cashflux-hook`, on the Docker gateway `172.30.10.1:9309`).
   A wrong or missing token gets 403. The right one runs
   `cashflux-request-update.sh`, whose only power is the sudo rule that starts
   `cashflux-autoupdate.service`.
4. `cashflux-autoupdate.sh` decides on its own: the newest `vX.Y.Z` tag on the
   fork, only if its image is published, never older than what runs or than
   `/opt/cashflux/.version-floor`. It copies the database with
   `sqlite3 .backup` to `/root/cashflux-safety/pre-deploy-<time>-<tag>.db`
   (keeps the last 10), pins the tag in `/opt/cashflux/.env` (previous in
   `.env.previous`), restarts the server and waits for `healthy`. If the new
   image does not become healthy, it puts the previous tag back.
5. `cashflux-autoupdate.timer` runs the same check daily at about 09:00 UTC, so a
   lost hook delivery costs at most a day.

`workflow_dispatch` runs of release.yml (confirm `yes`) still build `sha-` images
for testing, and never deploy.

## Watching and operating

```sh
journalctl -u cashflux-autoupdate -n 30 -o cat      # what the updater decided
journalctl -u cashflux-deploy-hook -n 30 -o cat     # hook requests
systemctl start cashflux-autoupdate                 # check now, by hand
grep CASHFLUX_TAG /opt/cashflux/.env /opt/cashflux/.env.previous
```

Manual rollback: set `CASHFLUX_TAG` in `/opt/cashflux/.env` to the old tag and
`docker compose up -d cashflux-server`. Migrations only move forward, so if the
new version changed the schema, restore the matching pre-deploy copy first
(stop the server, copy it over `/var/lib/cashflux/cashflux-server.db`, owner
65532). Note the updater will move forward again at the next check while a
newer tag exists; raise `.version-floor` or delete the bad tag first.

## Installing on a fresh droplet

```sh
apt-get install -y webhook && systemctl disable --now webhook
useradd --system --no-create-home --shell /usr/sbin/nologin cashflux-hook
install -d -m 0755 /opt/cashflux/bin /opt/cashflux-hook
install -m 0755 cashflux-autoupdate.sh /opt/cashflux/bin/
install -m 0755 cashflux-request-update.sh /opt/cashflux-hook/
install -m 0644 deploy-hooks.json /opt/cashflux-hook/
install -m 0440 sudoers-cashflux-deploy-hook /etc/sudoers.d/cashflux-deploy-hook && visudo -c
install -m 0644 cashflux-autoupdate.service cashflux-autoupdate.timer cashflux-deploy-hook.service /etc/systemd/system/
(umask 077; echo "CASHFLUX_DEPLOY_HOOK_SECRET=$(openssl rand -hex 32)" >/etc/cashflux/deploy-hook.env)
echo v1.20.0 >/opt/cashflux/.version-floor          # lowest release this box may run
ufw allow from 172.30.10.0/24 to 172.30.10.1 port 9309 proto tcp
cp Caddyfile /opt/cashflux/Caddyfile && docker compose -f /opt/cashflux/compose.yaml exec caddy caddy reload --config /etc/caddy/Caddyfile
systemctl daemon-reload && systemctl enable --now cashflux-deploy-hook cashflux-autoupdate.timer
```

Then put the same secret in the repository's `CASHFLUX_DEPLOY_HOOK_SECRET`
Actions secret and set the `CASHFLUX_DEPLOY_HOOK_URL` variable.

`/etc/cashflux` and `/opt/cashflux` stay root-only (they hold secrets and
`.env`); that is why the hook's files live in `/opt/cashflux-hook`.

## Bank feed (Teller)

The bank feed stays off until the Teller settings below are present. The
certificate, its private key, the signing key and the webhook secret go only
on the droplet. Never put them in the repository, an issue or a chat.

```sh
install -d -m 0750 -o root -g 65532 /etc/cashflux/teller
install -m 0440 -o root -g 65532 certificate.pem private_key.pem /etc/cashflux/teller/
```

Mount that folder read-only in the `cashflux-server` service of
`/opt/cashflux/compose.yaml`:

```yaml
    volumes:
      - /etc/cashflux/teller:/run/secrets/teller:ro
```

Then add the settings to `/opt/cashflux/.env`:

```sh
CASHFLUX_SERVER_TELLER_APP_ID=app_...
CASHFLUX_SERVER_TELLER_ENV=development           # sandbox while testing
CASHFLUX_SERVER_TELLER_CERT_FILE=/run/secrets/teller/certificate.pem
CASHFLUX_SERVER_TELLER_KEY_FILE=/run/secrets/teller/private_key.pem
CASHFLUX_SERVER_TELLER_SIGNING_KEY=...           # Teller's token signing public key
CASHFLUX_SERVER_TELLER_WEBHOOK_SECRET=...        # optional; webhooks speed up updates
CASHFLUX_SERVER_TELLER_POLL_INTERVAL=4h
```

Finally, run `docker compose up -d cashflux-server`. The server refuses to
start if a setting is inconsistent. For example, outside sandbox it needs a
certificate, and it always needs `CASHFLUX_SERVER_MASTER_KEY`. If Teller sends
webhooks, set their URL in the Teller dashboard to
`https://cash.emachado.ai/v1/bankfeed/teller/webhook`.

The release that adds the bank feed moves the database to schema 25. Older
images refuse that database. A rollback past that release therefore needs the
matching `pre-deploy-*.db` copy restored first (see "Manual rollback" above).
