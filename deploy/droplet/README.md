# cash.example.com — tag-driven automatic deploys

This fork's production droplet updates itself when a `vX.Y.Z` tag is pushed.
These files are the droplet's copies; `deploy/production/` describes upstream's
different layout (nginx, a git checkout under `/opt/CashFlux`) and is not used here.

## Releasing

```sh
tools/release.sh 1.20.0          # on a clean main that matches origin/main
git push --atomic origin main v1.20.0     # or pass --push to the script
```

`tools/release.sh` sets `internal/version/version.go`, turns the CHANGELOG's
Unreleased section into `[1.20.0] - <date>`, adds a DEVLOG entry, commits
`chore: release v1.20.0` and creates the tag, signed with the release key (see
"Signed releases"). Pushing the tag starts the chain:

1. `.github/workflows/release.yml` checks the commit (it is on `main`, it matches
   `version.go`, vet, govulncheck and the security-relevant tests pass), builds
   `Dockerfile.server` for linux/amd64, pushes
   `ghcr.io/emachado9202/cashflux:v1.20.0` plus a `sha-` tag, and signs the image
   digest with cosign under the workflow's own identity.
2. A separate job POSTs the `CASHFLUX_DEPLOY_HOOK_URL` secret
   (`https://cash.example.com/internal/deploy-hook`) with the
   `CASHFLUX_DEPLOY_HOOK_SECRET` secret in `X-Cashflux-Deploy-Token`. No tag or
   command travels with it.
3. Caddy forwards `/internal/deploy-hook` to `cashflux-deploy-hook.service`
   (`webhook`, user `cashflux-hook`, on the Docker gateway `172.30.10.1:9309`).
   A wrong or missing token gets 403. The right one runs
   `cashflux-request-update.sh`, whose only power is the sudo rule that starts
   `cashflux-autoupdate.service`.
4. `cashflux-autoupdate.sh` decides on its own: the newest `vX.Y.Z` tag on the
   fork, never older than what runs or than `/opt/cashflux/.version-floor`. The
   tag must be signed by a key in `/etc/cashflux/release-signers`, and the image
   must be signed by `release.yml` for that tag at that commit. It copies the
   database with `sqlite3 .backup` to
   `/root/cashflux-safety/pre-deploy-<time>-<tag>.db` (keeps the last 10), pins
   the verified image in `/opt/cashflux/.env` as
   `CASHFLUX_TAG=v1.20.0@sha256:...` (previous value in `.env.previous`),
   restarts the server and waits for `healthy`. If the new image does not become
   healthy, it puts the previous value back.
5. `cashflux-autoupdate.timer` runs the same check daily at about 09:00 UTC, so a
   lost hook delivery costs at most a day.

An image that is not published or not signed yet is a quiet "try again later"
for six hours after the tag, and an error after that. A failed check never stops
the running version.

`workflow_dispatch` runs of release.yml (confirm `yes`) still build `sha-` images
for testing, and never deploy.

## Watching and operating

```sh
journalctl -u cashflux-autoupdate -n 30 -o cat      # what the updater decided
journalctl -u cashflux-deploy-hook -n 30 -o cat     # hook requests
systemctl start cashflux-autoupdate                 # check now, by hand
grep CASHFLUX_TAG /opt/cashflux/.env /opt/cashflux/.env.previous
```

Manual rollback: set `CASHFLUX_TAG` in `/opt/cashflux/.env` to the whole value
in `.env.previous` (with its `@sha256:...` if it has one; a plain `vX.Y.Z` works
too) and `docker compose up -d cashflux-server`. Migrations only move forward, so if the
new version changed the schema, restore the matching pre-deploy copy first
(stop the server, copy it over `/var/lib/cashflux/cashflux-server.db`, owner
65532). Note the updater will move forward again at the next check while a
newer tag exists; raise `.version-floor` or delete the bad tag first.

## Signed releases

A stolen GitHub account or token can push tags, change the release workflow and
replace images. So the droplet trusts none of that by itself: it deploys only a
tag signed by a key that GitHub never holds, and only the image that
`release.yml` built from the signed commit. What is left to protect is the
signing key and the droplet.

### Turning it on, in this order

The updater already installed on the droplet stays in force, unsigned tags
included, until step 5 replaces it. Nothing changes there before that.

1. **Create the key** on the machine that cuts releases. Use it for nothing else.

   ```sh
   ssh-keygen -t ed25519 -C cashflux-release -f ~/.ssh/cashflux-release   # give it a passphrase
   git config --local cashflux.signingKey ~/.ssh/cashflux-release.pub     # in your clone
   ```

   Better still is a key that cannot be copied: `ssh-keygen -t ed25519-sk` on a
   security key, or a Secure Enclave key in an ssh agent such as Secretive (point
   the setting at its exported `.pub` file).

2. **On GitHub**, add the hook address as the *secret* `CASHFLUX_DEPLOY_HOOK_URL`
   and delete the variable of the same name. Variables are printed in the public
   Actions logs, so logs of earlier releases contain the address; delete those
   runs' logs if it should stay private.

3. **On the droplet**, install the public key and cosign:

   ```sh
   echo 'release@cashflux namespaces="git" ssh-ed25519 AAAA... cashflux-release' >/etc/cashflux/release-signers
   chown root:root /etc/cashflux/release-signers && chmod 644 /etc/cashflux/release-signers

   cd "$(mktemp -d)"
   curl -fsSLO https://github.com/sigstore/cosign/releases/download/v3.1.7/cosign-linux-amd64
   echo '51c91de4d1a42872db0067b48518175e8cb08f6c1d53c21bdc8cb1c552f53afe  cosign-linux-amd64' | sha256sum -c - &&
     install -m 0755 cosign-linux-amd64 /usr/local/bin/cosign
   git --version        # 2.34 or newer, for SSH signatures
   ```

   Type the key from your own machine; do not copy it from GitHub.

4. **Cut a release** with `tools/release.sh`. The old updater deploys it as
   before. Check that the workflow's "Check the signature" step passed, and from
   the droplet that its image verifies (fill in the version and its commit):

   ```sh
   T=v1.20.0; C=<full commit sha>
   cosign verify "ghcr.io/emachado9202/cashflux:$T" --certificate-github-workflow-sha "$C" \
     --certificate-identity "https://github.com/emachado9202/CashFlux/.github/workflows/release.yml@refs/tags/$T" \
     --certificate-oidc-issuer https://token.actions.githubusercontent.com \
     --certificate-github-workflow-trigger push
   ```

5. **Install the new updater and units**, from a checkout of that release:

   ```sh
   grep 'image:' /opt/cashflux/compose.yaml     # must be ghcr.io/emachado9202/cashflux:${CASHFLUX_TAG}
   install -d -m 0700 /root/cashflux-safety
   install -m 0755 cashflux-autoupdate.sh /opt/cashflux/bin/
   install -m 0644 cashflux-autoupdate.service cashflux-deploy-hook.service /etc/systemd/system/
   systemctl daemon-reload && systemctl restart cashflux-deploy-hook
   systemctl start cashflux-autoupdate && journalctl -u cashflux-autoupdate -n 5 -o cat
   ```

   Then check the signers file against the release you just made, so a typo in it
   shows now and not at the next release:

   ```sh
   T=v1.20.0; R="$(mktemp -d)"; git init -q --bare "$R"
   git -C "$R" fetch -q --depth=1 https://github.com/emachado9202/CashFlux.git "refs/tags/$T:refs/tags/$T"
   git -C "$R" -c gpg.ssh.allowedSignersFile=/etc/cashflux/release-signers verify-tag "$T"
   ```

   This must print `Good "git" signature for release@cashflux`. The updater should say it is already on the release. The plain tag in `.env` stays until
   the next release, which is the first one the new checks guard; watch that one.

### Changing or losing the key

- **Planned change**: add the new key as a second line in
  `/etc/cashflux/release-signers`, release with it, then remove the old line.
- **Lost key**: the droplet keeps running what it runs. Create a new key and
  replace the line, over SSH.
- **Stolen key**: remove its line at once. Do not rely on `valid-before`: the
  date compared is the one inside the tag, which whoever signs can choose.

### GitHub settings worth having

- Two-factor authentication with a passkey or security key on the account.
- A tag ruleset for `v*` that blocks updates and deletions and lets only you
  create tags, and a branch ruleset for `main` that blocks force pushes.
- Settings > Actions > General: read-only default workflow permissions, and
  require actions to be pinned to a full-length commit SHA.

These make an attack harder; the signature is what holds if they fail. One gap is
left: someone with the account might re-run a signed release's build on a runner
of their own, so look at Settings > Actions > Runners, which should be empty. An
attacker with the account can still stop updates, for example with a higher
unsigned tag, which the updater refuses until it is deleted.

### Upkeep

Dependabot updates the pinned actions. Update by hand: the cosign version in
`release.yml` together with its checksum above and the droplet's binary, and the
govulncheck version in `release.yml`. After changing the updater, run
`deploy/droplet/test-cashflux-autoupdate.sh` (needs Docker).

## Installing on a fresh droplet

First do steps 1 to 3 of "Signed releases", creating `/etc/cashflux` with
`install -d -m 0700 /etc/cashflux`. Then:

```sh
install -d -m 0700 /root/cashflux-safety
apt-get install -y git sqlite3 webhook && systemctl disable --now webhook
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
Actions secret and the address in the `CASHFLUX_DEPLOY_HOOK_URL` secret.

`/etc/cashflux` and `/opt/cashflux` stay root-only (they hold secrets and
`.env`); that is why the hook's files live in `/opt/cashflux-hook`.

## Bank feed (Plaid)

The bank feed stays off until the Plaid client id and secret below are
present. Both go only in `/etc/cashflux/cashflux.env` on the droplet, the
server's `env_file` (`/opt/cashflux/.env` only feeds compose, such as
`CASHFLUX_TAG`). Never put them in the repository, an issue or a chat. No
certificate or mounted file is needed.

Add the settings to `/etc/cashflux/cashflux.env`:

```sh
CASHFLUX_SERVER_PLAID_CLIENT_ID=...
CASHFLUX_SERVER_PLAID_SECRET=...                 # the secret for the chosen environment
CASHFLUX_SERVER_PLAID_ENV=sandbox                # sandbox while testing, then production
CASHFLUX_SERVER_PLAID_WEBHOOK_URL=https://cash.example.com/v1/bankfeed/plaid/webhook
CASHFLUX_SERVER_PLAID_POLL_INTERVAL=4h           # how often each login is checked; at least 15m
CASHFLUX_SERVER_PLAID_ITEM_LIMIT=10              # bank logins the plan pays for; 0 means no limit
```

Then run `docker compose up -d cashflux-server`. The server refuses to start
if a setting is inconsistent: a client id without a secret (or the reverse),
an environment other than `sandbox` or `production`, a webhook address that is
not `https`, a check more often than every 15 minutes, or no
`CASHFLUX_SERVER_MASTER_KEY`. The webhook is optional but makes new
transactions arrive within minutes; the server checks each login on the poll
interval either way. Plaid signs every webhook, and the server checks that
signature against Plaid's published keys before acting on one.

`CASHFLUX_SERVER_PLAID_BASE_URL` exists only for tests against a fake Plaid;
leave it unset.

The release that adds the bank feed moves the database to schema 25. A test
database that ran an earlier, unreleased build of that schema must be
recreated. Older
images refuse that database. A rollback past that release therefore needs the
matching `pre-deploy-*.db` copy restored first (see "Manual rollback" above).

## Push notifications

The server can tell a household's devices when a bank fetch brings new
transactions, or when a bank needs signing in again. The text names the bank
and a count ("3 new transactions"); it never carries an amount, a merchant or
an account. It is off until a contact address is set in
`/etc/cashflux/cashflux.env`:

```sh
CASHFLUX_SERVER_PUSH_CONTACT=mailto:ops@example.com   # or an https:// address
```

Then run `docker compose up -d cashflux-server`. The address is sent to the
browser makers' push services (Apple, Google, Mozilla, Microsoft) with every
notification, so they can reach the operator about a problem; nobody in the
household sees it. The server makes its own signing key on first start and
keeps it in the database, so there is nothing else to configure. Do not delete
that key: every device would have to turn notifications on again.

Each person turns notifications on per device, in Settings. On an iPhone or
iPad that works only in the app added to the Home Screen. Notifications go
only to those push services; the server refuses any other address a device
gives it.

The release that adds push notifications moves the database to schema 26.
Older images refuse that database, so a rollback past that release needs the
matching `pre-deploy-*.db` copy restored first (see "Manual rollback" above).
