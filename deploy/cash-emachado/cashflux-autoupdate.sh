#!/usr/bin/env bash
# Move the cash.emachado.ai droplet to the newest released CashFlux image.
#
# Installed at /opt/cashflux/bin/cashflux-autoupdate.sh and run only by
# cashflux-autoupdate.service, which is started two ways:
#   - the deploy hook, when the release workflow POSTs /internal/deploy-hook
#   - cashflux-autoupdate.timer, daily, in case a hook delivery is lost
#
# The hook carries no tag and no command. Which version runs is decided here:
# the newest vX.Y.Z tag on the fork, if its image is published, and never a
# version older than the one running or than the floor in VERSION_FLOOR_FILE.
# A compromised Actions run can ask for a check but cannot choose the image.
#
# Every deploy copies the database first, waits for the container to report
# healthy, and puts the previous image back if it does not.
set -euo pipefail

APP_DIR="${CASHFLUX_APP_DIR:-/opt/cashflux}"
ENV_FILE="${APP_DIR}/.env"
VERSION_FLOOR_FILE="${APP_DIR}/.version-floor"
REMOTE="${CASHFLUX_REMOTE:-https://github.com/emachado9202/CashFlux.git}"
IMAGE_REPO="${CASHFLUX_IMAGE_REPO:-ghcr.io/emachado9202/cashflux}"
DB_FILE="${CASHFLUX_DB_FILE:-/var/lib/cashflux/cashflux-server.db}"
BACKUP_DIR="${CASHFLUX_BACKUP_DIR:-/root/cashflux-safety}"
BACKUPS_KEPT="${CASHFLUX_BACKUPS_KEPT:-10}"
HEALTH_TIMEOUT="${CASHFLUX_HEALTH_TIMEOUT:-240}"
SERVICE="cashflux-server"

log() { echo "[$(date -u +%Y-%m-%dT%H:%M:%SZ)] $*"; }
die() { echo "FAILED: $*" >&2; exit 1; }

# One run at a time, whichever trigger started it.
exec 9>/run/lock/cashflux-autoupdate.lock
flock -n 9 || { log "another update is running; leaving it to finish"; exit 0; }

cd "${APP_DIR}" || die "no app dir at ${APP_DIR}"

# semver_ge A B: true when version A >= version B (both vX.Y.Z).
semver_ge() { [ "$(printf '%s\n%s\n' "$1" "$2" | sort -V | tail -1)" = "$1" ]; }
is_release() { [[ "$1" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; }

current_tag() { sed -n 's/^CASHFLUX_TAG=//p' "${ENV_FILE}" | head -1; }
set_tag() {
  local tmp
  tmp="$(mktemp "${ENV_FILE}.XXXXXX")"
  sed "s/^CASHFLUX_TAG=.*/CASHFLUX_TAG=$1/" "${ENV_FILE}" >"${tmp}"
  grep -qx "CASHFLUX_TAG=$1" "${tmp}" || { rm -f "${tmp}"; die "could not pin $1 in ${ENV_FILE}"; }
  chmod --reference="${ENV_FILE}" "${tmp}"
  mv "${tmp}" "${ENV_FILE}"
}

# wait_healthy: true once the server container reports healthy, false if it
# reports unhealthy, stops, or takes longer than HEALTH_TIMEOUT seconds.
wait_healthy() {
  local deadline=$((SECONDS + HEALTH_TIMEOUT)) id status
  while [ "${SECONDS}" -lt "${deadline}" ]; do
    id="$(docker compose ps -q "${SERVICE}" 2>/dev/null || true)"
    if [ -n "${id}" ]; then
      status="$(docker inspect -f '{{if .State.Health}}{{.State.Health.Status}}{{else}}{{.State.Status}}{{end}}' "${id}" 2>/dev/null || true)"
      case "${status}" in
        healthy) return 0 ;;
        unhealthy | exited | dead) return 1 ;;
      esac
    fi
    sleep 5
  done
  return 1
}

log "reading release tags from ${REMOTE}"
LATEST="$(git ls-remote --tags --refs "${REMOTE}" 'v*' || die "cannot read tags from ${REMOTE}")"
LATEST="$(printf '%s\n' "${LATEST}" |
  sed -n 's#.*refs/tags/\(v[0-9]*\.[0-9]*\.[0-9]*\)$#\1#p' | sort -V | tail -1)"
if ! is_release "${LATEST}"; then
  log "no vX.Y.Z release tags on ${REMOTE} yet; nothing to do"
  exit 0
fi

CURRENT="$(current_tag)"
[ -n "${CURRENT}" ] || die "CASHFLUX_TAG is not set in ${ENV_FILE}"
FLOOR="$(tr -d '[:space:]' <"${VERSION_FLOOR_FILE}" 2>/dev/null || true)"
log "running=${CURRENT} latest=${LATEST} floor=${FLOOR:-none}"

if [ "${CURRENT}" = "${LATEST}" ]; then
  log "already on ${LATEST}; nothing to do"
  exit 0
fi
# Never move backwards: not below the floor (which covers tags inherited from
# upstream that this fork never built), and not below a release already running.
if is_release "${FLOOR}" && ! semver_ge "${LATEST}" "${FLOOR}"; then
  log "${LATEST} is older than the floor ${FLOOR}; leaving ${CURRENT} running"
  exit 0
fi
if is_release "${CURRENT}" && semver_ge "${CURRENT}" "${LATEST}"; then
  log "${CURRENT} is not older than ${LATEST}; leaving it running"
  exit 0
fi

# The tag exists minutes before its image finishes building, so this is the
# common case for an early hook, not an edge one.
if ! docker manifest inspect "${IMAGE_REPO}:${LATEST}" >/dev/null 2>&1; then
  log "image ${IMAGE_REPO}:${LATEST} is not published yet; leaving ${CURRENT} running"
  exit 0
fi

log "pulling ${IMAGE_REPO}:${LATEST}"
docker pull -q "${IMAGE_REPO}:${LATEST}" >/dev/null || die "pull failed; ${CURRENT} still running"

# A consistent copy of the live database, taken through SQLite so the WAL is
# included. Migrations only move forward, so this copy is the way back.
mkdir -p "${BACKUP_DIR}"
BACKUP="${BACKUP_DIR}/pre-deploy-$(date -u +%Y%m%dT%H%M%SZ)-${LATEST}.db"
sqlite3 "${DB_FILE}" ".backup '${BACKUP}'" || die "database backup failed; ${CURRENT} still running"
chmod 600 "${BACKUP}"
log "database copied to ${BACKUP}"
# Names are ours (no spaces), so ls ordering by time is safe here.
# shellcheck disable=SC2012
ls -1t "${BACKUP_DIR}"/pre-deploy-*.db 2>/dev/null | tail -n +"$((BACKUPS_KEPT + 1))" | xargs -r rm -f

cp -p "${ENV_FILE}" "${ENV_FILE}.previous"
set_tag "${LATEST}"
log "starting ${LATEST}"
docker compose up -d "${SERVICE}"

if wait_healthy; then
  log "deployed ${LATEST} (previous ${CURRENT}; database copy ${BACKUP})"
  exit 0
fi

log "${LATEST} did not become healthy; last log lines:"
docker compose logs --tail 50 "${SERVICE}" || true
log "rolling back to ${CURRENT}"
set_tag "${CURRENT}"
docker compose up -d "${SERVICE}"
if wait_healthy; then
  die "${LATEST} failed its health check; rolled back to ${CURRENT}. If it changed the database schema, restore ${BACKUP}."
fi
die "${LATEST} failed and ${CURRENT} is not healthy either; restore ${BACKUP} and check the server by hand"
