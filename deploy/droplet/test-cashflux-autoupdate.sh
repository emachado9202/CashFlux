#!/usr/bin/env bash
# Tests for cashflux-autoupdate.sh: deploy/droplet/test-cashflux-autoupdate.sh
#
# The updater takes no path or repository from its environment, so it is tested
# at its real paths, as root, in a throwaway Linux container (needs Docker).
# git, ssh-keygen and the keys are real; docker, cosign and sqlite3 are stubs in
# /usr/local/bin. git is wrapped only to turn the GitHub URL into a local
# repository, since the updater ignores git configuration.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
if [ "${1:-}" != "--in-container" ]; then
  exec docker run --rm -v "${HERE}:/src:ro" ubuntu:24.04 bash -c '
    apt-get update -qq && apt-get install -qq -y git openssh-client >/dev/null 2>&1 &&
    exec bash /src/test-cashflux-autoupdate.sh --in-container'
fi
[ -f /.dockerenv ] || { echo "refusing to run outside a container" >&2; exit 1; }

UPSTREAM=/work/upstream
KEYS=/work/keys
STATE=/work/state
SIGNERS=/etc/cashflux/release-signers
ENV_FILE=/opt/cashflux/.env
GOOD="sha256:$(printf 'a%.0s' {1..64})"
OLD="sha256:$(printf 'b%.0s' {1..64})"
mkdir -p "${KEYS}" /opt/cashflux /etc/cashflux
export GIT_CONFIG_GLOBAL=/work/gitconfig
git config --global user.name Test
git config --global user.email test@example.com
git config --global init.defaultBranch main
for key in owner stranger; do ssh-keygen -q -t ed25519 -N '' -C "${key}" -f "${KEYS}/${key}"; done

# ---- stubs -----------------------------------------------------------------
cat >/usr/local/bin/git <<'STUB'
#!/bin/bash
exec /usr/bin/git "${@/#https:\/\/github.com\/emachado9202\/CashFlux.git//work/upstream}"
STUB
cat >/usr/local/bin/docker <<'STUB'
#!/bin/bash
echo "docker $*" >>/work/state/calls
pin="$(sed -n 's/^CASHFLUX_TAG=//p' /opt/cashflux/.env)"
case "$*" in
  "manifest inspect -v "*)
    [ -f /work/state/manifest ] || { echo "manifest unknown" >&2; exit 1; }
    cat /work/state/manifest ;;
  "compose config --images") echo "$(cat /work/state/compose-repo):${CASHFLUX_TAG-${pin}}" ;;
  "compose ps -q "*) echo container ;;
  "compose up "*) echo "up ${CASHFLUX_TAG-${pin}}" >>/work/state/calls
    [ "${pin}" != "$(cat /work/state/up-fails 2>/dev/null)" ] ;;
  "inspect -f "*) if [ "${pin}" = "$(cat /work/state/unhealthy 2>/dev/null)" ]; then echo unhealthy; else echo healthy; fi ;;
esac
STUB
cat >/work/cosign <<'STUB'
#!/bin/bash
printf '%s\n' "$@" >/work/state/cosign-args
echo "cosign says $(cat /work/state/cosign-rc)" >&2
exit "$(cat /work/state/cosign-rc)"
STUB
cat >/usr/local/bin/sqlite3 <<'STUB'
#!/bin/bash
echo "sqlite3 $*" >>/work/state/calls
target="${2#.backup \'}"; echo copy >"${target%\'}"
STUB
chmod +x /usr/local/bin/{git,docker,sqlite3} /work/cosign

# ---- fixture ---------------------------------------------------------------
sign_tag() { # KEY TAG [REV]
  git -C "${UPSTREAM}" -c gpg.format=ssh -c user.signingkey="${KEYS}/$1.pub" tag -s -m "$2" "$2" "${3:-HEAD}" 2>/dev/null
}
manifest() {
  printf '{\n\t"Ref": "x",\n\t"Descriptor": {\n\t\t"mediaType": "m",\n\t\t"digest": "%s",\n\t\t"size": 1\n\t},\n\t"OCIManifest": {\n\t\t"digest": "sha256:other"\n\t}\n}\n' "$1"
}
setup() { # a droplet on v1.0.0, and a correctly released v1.1.0
  rm -rf "${UPSTREAM}" "${STATE}" /opt/cashflux/.env* /root/cashflux-safety "${SIGNERS}"
  mkdir -p "${STATE}"
  git init --quiet "${UPSTREAM}"
  git -C "${UPSTREAM}" config uploadpack.allowFilter true
  git -C "${UPSTREAM}" commit --quiet --allow-empty -m one
  sign_tag owner v1.0.0
  git -C "${UPSTREAM}" commit --quiet --allow-empty -m two
  sign_tag owner v1.1.0
  COMMIT="$(git -C "${UPSTREAM}" rev-parse HEAD)"
  printf 'OTHER=1\nCASHFLUX_TAG=v1.0.0\n' >"${ENV_FILE}"
  chmod 600 "${ENV_FILE}"
  echo v0.9.0 >/opt/cashflux/.version-floor
  echo "release@cashflux namespaces=\"git\" $(cat "${KEYS}/owner.pub")" >"${SIGNERS}"
  chmod 644 "${SIGNERS}"; chown root:root "${SIGNERS}"; chmod 755 /etc/cashflux
  manifest "${GOOD}" >"${STATE}/manifest"
  echo ghcr.io/emachado9202/cashflux >"${STATE}/compose-repo"
  echo 0 >"${STATE}/cosign-rc"
  touch "${STATE}/calls"
  install -m 0755 /work/cosign /usr/local/bin/cosign
}
retag() { git -C "${UPSTREAM}" tag -d v1.1.0 >/dev/null; }
run() { # like systemd: no HOME, nothing inherited
  RC=0
  OUT="$(env -i "$@" /bin/bash /src/cashflux-autoupdate.sh 2>&1)" || RC=$?
}

# ---- assertions ------------------------------------------------------------
PASSED=0; FAILED=0
check() { # DESCRIPTION COMMAND...
  local what="$1"; shift
  if "$@"; then PASSED=$((PASSED + 1)); else
    FAILED=$((FAILED + 1)); echo "    not ok: ${what}"; printf '      rc=%s\n%s\n' "${RC}" "${OUT}"
  fi
}
says() { grep -qF -- "$1" <<<"${OUT}"; }
pinned() { [ "$(sed -n 's/^CASHFLUX_TAG=//p' "${ENV_FILE}")" = "$1" ]; }
called() { grep -qF -- "$1" "${STATE}/calls"; }
not() { ! "$@"; }
rc() { [ "${RC}" -eq "$1" ]; }
test_case() { echo "- $1"; setup; }
untouched() { # the old version keeps running and nothing was pulled or copied
  check "still pinned to v1.0.0" pinned v1.0.0
  check "no pull" not called "docker pull"
  check "no restart" not called "compose up"
  check "no database copy" not called sqlite3
}
refused() { # MESSAGE
  check "fails" rc 1
  check "says: $1" says "$1"
  untouched
}

# ---- cases -----------------------------------------------------------------
test_case "a signed release is deployed by digest"
run
check "succeeds" rc 0
check "pinned by digest" pinned "v1.1.0@${GOOD}"
check "pulled by digest" called "docker pull -q ghcr.io/emachado9202/cashflux:v1.1.0@${GOOD}"
check "started on the digest" called "up v1.1.0@${GOOD}"
check "database copied" called ".backup '/root/cashflux-safety/pre-deploy-"
check "previous value kept" grep -qx CASHFLUX_TAG=v1.0.0 "${ENV_FILE}.previous"
check "other settings kept" grep -qx OTHER=1 "${ENV_FILE}"
check "mode of .env kept" [ "$(stat -c %a "${ENV_FILE}")" = 600 ]
check "exact cosign arguments" diff - "${STATE}/cosign-args" <<ARGS
verify
--certificate-identity
https://github.com/emachado9202/CashFlux/.github/workflows/release.yml@refs/tags/v1.1.0
--certificate-oidc-issuer
https://token.actions.githubusercontent.com
--certificate-github-workflow-sha
${COMMIT}
--certificate-github-workflow-trigger
push
ghcr.io/emachado9202/cashflux@${GOOD}
ARGS

test_case "already current, plain tag"
sed -i 's/v1.0.0/v1.1.0/' "${ENV_FILE}"
run
check "succeeds" rc 0
check "nothing to do" says "already on v1.1.0"
check "docker not used" not grep -q . "${STATE}/calls"

test_case "already current, pinned by digest"
sed -i "s/v1.0.0/v1.1.0@${OLD}/" "${ENV_FILE}"
run
check "succeeds" rc 0
check "nothing to do" says "already on v1.1.0"
check "value unchanged" pinned "v1.1.0@${OLD}"

test_case "never older than what runs"
sed -i "s/v1.0.0/v2.0.0@${OLD}/" "${ENV_FILE}"
run
check "succeeds" rc 0
check "leaves it" says "v2.0.0 is not older than v1.1.0"

test_case "never older than the floor"
echo v1.2.0 >/opt/cashflux/.version-floor
run
check "succeeds" rc 0
check "says why" says "older than the floor"
untouched

test_case "unsigned annotated tag"
retag; git -C "${UPSTREAM}" tag -a -m x v1.1.0
run; refused "has no SSH signature"

test_case "lightweight tag"
retag; git -C "${UPSTREAM}" tag v1.1.0
run; refused "lightweight tag"

test_case "tag signed by an unknown key"
retag; sign_tag stranger v1.1.0
run; refused "not signed by a key"

test_case "signed tag altered afterwards"
git -C "${UPSTREAM}" cat-file tag v1.1.0 | sed "s/^object .*/object $(git -C "${UPSTREAM}" rev-parse HEAD~1)/" >/work/altered
git -C "${UPSTREAM}" update-ref refs/tags/v1.1.0 "$(git -C "${UPSTREAM}" hash-object -t tag -w /work/altered)"
run; refused "not signed by a key"

test_case "old signed tag offered under a new name"
git -C "${UPSTREAM}" update-ref refs/tags/v1.2.0 "$(git -C "${UPSTREAM}" rev-parse refs/tags/v1.0.0)"
run; refused "signed tag of another name"

test_case "signed tag of a tag"
retag; sign_tag owner v1.1.0 v1.0.0
run; refused "does not point at a commit"

test_case "image built from another commit, or any failed verification"
echo 1 >"${STATE}/cosign-rc"
run; refused "is not a verified build of v1.1.0"
check "shows cosign's reason" says "cosign says 1"

test_case "image not published yet"
rm "${STATE}/manifest"
run
check "quiet" rc 0
check "says why" says "is not published yet"
untouched

test_case "image not signed yet"
echo 10 >"${STATE}/cosign-rc"
run
check "quiet" rc 0
check "says why" says "is not signed yet"
untouched

test_case "image still unsigned long after the tag"
retag; GIT_COMMITTER_DATE="$(date -d '1 day ago' -R)" sign_tag owner v1.1.0
echo 10 >"${STATE}/cosign-rc"
run; refused "hours after the tag"

test_case "registry gives no usable digest"
manifest "sha256:short" >"${STATE}/manifest"
run; refused "gave no digest"

test_case "multi-platform index"
{ echo "["; manifest "${GOOD}"; echo "]"; } >"${STATE}/manifest"
run; refused "not a single-platform image"

test_case "cosign missing"
rm /usr/local/bin/cosign
run; refused "cosign is not installed"

test_case "allowed signers missing"
rm "${SIGNERS}"
run; refused "missing or not a regular file"

test_case "allowed signers empty"
echo "# no keys" >"${SIGNERS}"
run; refused "lists no key"

test_case "allowed signers writable by the group"
chmod 664 "${SIGNERS}"
run; refused "writable by others than root"

test_case "allowed signers owned by someone else"
chown 1000 "${SIGNERS}"
run; refused "not owned by root"

test_case "allowed signers in a writable directory"
chmod 777 /etc/cashflux
run; refused "writable by others than root"

test_case "allowed signers is a symbolic link"
mv "${SIGNERS}" /work/linked; ln -s /work/linked "${SIGNERS}"
run; refused "missing or not a regular file"

test_case "compose file runs another image"
echo example.com/other >"${STATE}/compose-repo"
run; refused "compose.yaml does not use"

test_case "environment cannot redirect or skip anything"
retag; git -C "${UPSTREAM}" tag -a -m x v1.1.0
run ALLOWED_SIGNERS=/dev/null CASHFLUX_REMOTE=/work/other CASHFLUX_IMAGE_REPO=example.com/x CASHFLUX_TAG=v9.9.9
refused "has no SSH signature"

for how in unhealthy up-fails; do
  for before in v1.0.0 "v1.0.0@${OLD}"; do
    test_case "rollback to ${before:0:20} (${how})"
    sed -i "s/^CASHFLUX_TAG=.*/CASHFLUX_TAG=${before}/" "${ENV_FILE}"
    echo "v1.1.0@${GOOD}" >"${STATE}/${how}"
    run
    check "fails" rc 1
    check "says so" says "rolled back to v1.0.0"
    check "exact previous value" pinned "${before}"
    check "restarted on it" [ "$(tail -n 4 "${STATE}/calls" | grep '^up ')" = "up ${before}" ]
  done
done

echo "${PASSED} checks passed, ${FAILED} failed"
[ "${FAILED}" -eq 0 ]
