#!/usr/bin/env bash
# Move the cash.example.com droplet to the newest released CashFlux image.
#
# Installed at /opt/cashflux/bin/cashflux-autoupdate.sh and run only by
# cashflux-autoupdate.service, which is started two ways:
#   - the deploy hook, when the release workflow POSTs /internal/deploy-hook
#   - cashflux-autoupdate.timer, daily, in case a hook delivery is lost
#
# The hook carries no tag and no command. Which version runs is decided here:
# the newest vX.Y.Z tag on the fork, and never a version older than the one
# running or than the floor in VERSION_FLOOR_FILE.
#
# Why a published tag is not enough. Whoever takes over the GitHub account, a
# token or a workflow can push a tag, rewrite release.yml in the commit it
# points at, and replace the image behind any tag. So no check that lives on
# GitHub can be trusted here. Before an image is pulled, two things must hold:
#   1. The tag is signed by a key listed in ALLOWED_SIGNERS, a root-owned file
#      on this machine. GitHub never holds that key. This is the anchor: it
#      fixes the version and the exact commit.
#   2. The image digest is signed by release.yml running for that tag at that
#      commit (cosign, GitHub's OIDC identity). As the commit is the one the
#      owner signed, so is the workflow that built the image.
# The digest is resolved once and is what gets verified, pulled and pinned; a
# tag moved afterwards changes nothing.
#
# What remains trusted: the signing key, this machine, GitHub's and Sigstore's
# infrastructure, what the build downloads, and the machine the build ran on.
# The last one is a known gap: whoever holds the GitHub account might register
# their own runner under the label release.yml asks for and re-run the build of
# a signed tag there. The certificate records the kind of runner, but cosign has
# no option to require GitHub's.
#
# Anything missing or failing leaves the current version running. There is no
# setting that skips a check, and the names below are constants, not
# environment overrides, for the same reason. A fork edits them here.
#
# Every deploy copies the database first, waits for the container to report
# healthy, and puts the previous image back if it does not.
set -euo pipefail
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

GITHUB_REPO="emachado9202/CashFlux"
REMOTE="https://github.com/${GITHUB_REPO}.git"
IMAGE_REPO="ghcr.io/emachado9202/cashflux"
RELEASE_WORKFLOW="https://github.com/${GITHUB_REPO}/.github/workflows/release.yml"
OIDC_ISSUER="https://token.actions.githubusercontent.com"
ALLOWED_SIGNERS="/etc/cashflux/release-signers"

APP_DIR="/opt/cashflux"
ENV_FILE="${APP_DIR}/.env"
VERSION_FLOOR_FILE="${APP_DIR}/.version-floor"
DB_FILE="/var/lib/cashflux/cashflux-server.db"
BACKUP_DIR="/root/cashflux-safety"
BACKUPS_KEPT=10
HEALTH_TIMEOUT=240
SERVICE="cashflux-server"
# A release normally has its signed image within half an hour of the tag. Until
# this many seconds have passed its absence is normal; later it is an error.
PUBLISH_GRACE=21600

# A CASHFLUX_TAG in the environment would win over the one in .env.
unset CASHFLUX_TAG

log() { echo "[$(date -u +%Y-%m-%dT%H:%M:%SZ)] $*"; }
die() { echo "FAILED: $*" >&2; exit 1; }

# One run at a time, whichever trigger started it.
exec 9>/run/lock/cashflux-autoupdate.lock
flock -n 9 || { log "another update is running; leaving it to finish"; exit 0; }

cd "${APP_DIR}" || die "no app dir at ${APP_DIR}"

# semver_ge A B: true when version A >= version B (both vX.Y.Z).
semver_ge() { [ "$(printf '%s\n%s\n' "$1" "$2" | sort -V | tail -1)" = "$1" ]; }
is_release() { [[ "$1" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; }

# CASHFLUX_TAG holds vX.Y.Z@sha256:<digest>, or a plain vX.Y.Z written by an older
# updater or by hand. Compose reads both as "image: repo:${CASHFLUX_TAG}"; with a
# digest Docker ignores the tag part, which then only says which version it is.
version_of() { printf '%s\n' "${1%%@*}"; }
current_pin() { sed -n 's/^CASHFLUX_TAG=//p' "${ENV_FILE}" | head -1; }
set_pin() {
  local tmp
  tmp="$(mktemp "${ENV_FILE}.XXXXXX")"
  sed "s/^CASHFLUX_TAG=.*/CASHFLUX_TAG=$1/" "${ENV_FILE}" >"${tmp}"
  grep -qFx "CASHFLUX_TAG=$1" "${tmp}" || { rm -f "${tmp}"; die "could not pin $1 in ${ENV_FILE}"; }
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

# check_signers_file: only root may decide which keys can release.
check_signers_file() {
  local path mode
  [ -f "${ALLOWED_SIGNERS}" ] && [ ! -L "${ALLOWED_SIGNERS}" ] ||
    die "${ALLOWED_SIGNERS} is missing or not a regular file; no release can be verified"
  for path in "${ALLOWED_SIGNERS}" "$(dirname "${ALLOWED_SIGNERS}")"; do
    [ "$(stat -c %u "${path}")" = 0 ] || die "${path} is not owned by root"
    mode="$(stat -c %a "${path}")"
    [ $((8#${mode} & 8#022)) -eq 0 ] || die "${path} is writable by others than root (mode ${mode})"
  done
  grep -qE '^[^#[:space:]]' "${ALLOWED_SIGNERS}" || die "${ALLOWED_SIGNERS} lists no key"
}

# git_clean: git without any configuration, credentials or helpers of the
# machine. Only SSH signatures count, so the other formats have no verifier.
git_clean() {
  env -i PATH="${PATH}" HOME="${WORK}" GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null \
    GIT_TERMINAL_PROMPT=0 \
    git -c gpg.format=ssh -c gpg.ssh.program=ssh-keygen \
    -c "gpg.ssh.allowedSignersFile=${ALLOWED_SIGNERS}" -c gpg.minTrustLevel=fully \
    -c gpg.openpgp.program=/bin/false -c gpg.x509.program=/bin/false "$@"
}

# verify_tag TAG: check the owner's signature on TAG and set TAG_COMMIT and
# TAG_TIME from the signed object itself.
verify_tag() {
  local tag="$1" repo="${WORK}/tag.git" header out
  git_clean init --quiet --bare "${repo}"
  # Into an empty repository and only this tag, without files: nothing else the
  # remote holds can take part.
  git_clean -C "${repo}" fetch --quiet --depth=1 --no-tags --filter=tree:0 \
    "${REMOTE}" "refs/tags/${tag}:refs/tags/${tag}" || die "cannot fetch tag ${tag}"
  [ "$(git_clean -C "${repo}" cat-file -t "refs/tags/${tag}")" = tag ] ||
    die "${tag} is a lightweight tag, so it carries no signature"
  git_clean -C "${repo}" cat-file tag "refs/tags/${tag}" >"${WORK}/tag"
  grep -qFx -e '-----BEGIN SSH SIGNATURE-----' "${WORK}/tag" || die "${tag} has no SSH signature"
  out="$(git_clean -C "${repo}" verify-tag "refs/tags/${tag}" 2>&1)" ||
    die "${tag} is not signed by a key in ${ALLOWED_SIGNERS}: ${out}"
  # The signature covers the name inside the object, not the ref it was fetched
  # from: without this an old signed tag could be offered under a new name.
  header="$(sed '/^$/q' "${WORK}/tag")"
  [ "$(sed -n 's/^tag //p' <<<"${header}")" = "${tag}" ] ||
    die "the tag object behind ${tag} is a signed tag of another name"
  [ "$(sed -n 's/^type //p' <<<"${header}")" = commit ] || die "${tag} does not point at a commit"
  TAG_COMMIT="$(sed -n 's/^object //p' <<<"${header}")"
  [[ "${TAG_COMMIT}" =~ ^[0-9a-f]{40}$ ]] || die "${tag} names no commit"
  TAG_TIME="$(sed -n 's/^tagger .* \([0-9][0-9]*\) [-+][0-9]*$/\1/p' <<<"${header}")"
  [[ "${TAG_TIME}" =~ ^[0-9]+$ ]] || die "${tag} has no date"
  log "${tag} is signed by the owner, commit ${TAG_COMMIT}"
}

# not_yet WHAT: the tag exists before its image and signature do, so an early
# check stops quietly. Once the release should long be finished, say so.
not_yet() {
  if [ $(($(date +%s) - TAG_TIME)) -gt "${PUBLISH_GRACE}" ]; then
    die "$1, hours after the tag; see the release workflow. ${CURRENT} still running"
  fi
  log "$1 yet; leaving ${CURRENT} running"
  exit 0
}

# resolve_digest TAG: set DIGEST to what IMAGE_REPO:TAG points at right now.
resolve_digest() {
  local out
  if ! out="$(docker manifest inspect -v "${IMAGE_REPO}:$1" 2>&1)"; then
    case "${out,,}" in
      *"manifest unknown"* | *"no such manifest"*) not_yet "image ${IMAGE_REPO}:$1 is not published" ;;
    esac
    die "cannot look up ${IMAGE_REPO}:$1: ${out}"
  fi
  # One plain manifest prints an object, a multi-platform index an array whose
  # digests are not the index's own. release.yml publishes the first kind.
  [ "${out:0:1}" = "{" ] || die "${IMAGE_REPO}:$1 is not a single-platform image"
  DIGEST="$(awk -F'"' '/"Descriptor"/ {on = 1} on && $2 == "digest" {print $4; exit}' <<<"${out}")"
  [[ "${DIGEST}" =~ ^sha256:[0-9a-f]{64}$ ]] || die "the registry gave no digest for ${IMAGE_REPO}:$1"
}

# verify_image TAG: DIGEST must be signed by release.yml, run by the push of TAG
# at the commit the owner signed. cosign exits 10 when there is no signature.
verify_image() {
  local out rc=0
  out="$(cosign verify \
    --certificate-identity "${RELEASE_WORKFLOW}@refs/tags/$1" \
    --certificate-oidc-issuer "${OIDC_ISSUER}" \
    --certificate-github-workflow-sha "${TAG_COMMIT}" \
    --certificate-github-workflow-trigger push \
    "${IMAGE_REPO}@${DIGEST}" 2>&1)" || rc=$?
  [ "${rc}" -ne 10 ] || not_yet "image ${IMAGE_REPO}:$1 is not signed"
  [ "${rc}" -eq 0 ] || die "image ${IMAGE_REPO}@${DIGEST} is not a verified build of $1: ${out}"
  log "${DIGEST} was built and signed by release.yml for $1"
}

WORK="$(mktemp -d)"
trap 'rm -rf "${WORK}"' EXIT

log "reading release tags from ${REMOTE}"
LATEST="$(git_clean ls-remote --tags --refs "${REMOTE}" 'v*' || die "cannot read tags from ${REMOTE}")"
LATEST="$(printf '%s\n' "${LATEST}" |
  sed -n 's#.*refs/tags/\(v[0-9]*\.[0-9]*\.[0-9]*\)$#\1#p' | sort -V | tail -1)"
if ! is_release "${LATEST}"; then
  log "no vX.Y.Z release tags on ${REMOTE} yet; nothing to do"
  exit 0
fi

CURRENT_PIN="$(current_pin)"
CURRENT="$(version_of "${CURRENT_PIN}")"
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

command -v cosign >/dev/null || die "cosign is not installed; ${CURRENT} still running"
check_signers_file
verify_tag "${LATEST}"
resolve_digest "${LATEST}"
verify_image "${LATEST}"

PIN="${LATEST}@${DIGEST}"
# The compose file belongs to this machine; make sure it runs what was verified.
CASHFLUX_TAG="${PIN}" docker compose config --images | grep -Fx "${IMAGE_REPO}:${PIN}" >/dev/null ||
  die "${APP_DIR}/compose.yaml does not use ${IMAGE_REPO}:\${CASHFLUX_TAG}; ${CURRENT} still running"
log "pulling ${IMAGE_REPO}:${PIN}"
docker pull -q "${IMAGE_REPO}:${PIN}" >/dev/null || die "pull failed; ${CURRENT} still running"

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
set_pin "${PIN}"
log "starting ${LATEST}"
if docker compose up -d "${SERVICE}" && wait_healthy; then
  log "deployed ${LATEST} (previous ${CURRENT}; database copy ${BACKUP})"
  exit 0
fi

log "${LATEST} did not become healthy; last log lines:"
docker compose logs --tail 50 "${SERVICE}" || true
log "rolling back to ${CURRENT}"
set_pin "${CURRENT_PIN}"
if docker compose up -d "${SERVICE}" && wait_healthy; then
  die "${LATEST} failed its health check; rolled back to ${CURRENT}. If it changed the database schema, restore ${BACKUP}."
fi
die "${LATEST} failed and ${CURRENT} is not healthy either; restore ${BACKUP} and check the server by hand"
