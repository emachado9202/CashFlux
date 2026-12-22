#!/usr/bin/env bash
# Cut a CashFlux release: tools/release.sh 1.20.0 [--push]
#
# On a clean, up-to-date main it:
#   1. sets internal/version/version.go to the new version (release.yml refuses
#      a tag that disagrees with it),
#   2. turns CHANGELOG.md's "Unreleased" section into "[X.Y.Z] - today" under a
#      fresh empty "Unreleased", and adds a DEVLOG entry,
#   3. commits "chore: release vX.Y.Z" and creates the signed tag vX.Y.Z.
#
# The tag must be signed with the SSH key the droplet trusts; it deploys nothing
# else. Name that key's public half (the private half stays beside it, in the
# ssh agent or on a security key) in CASHFLUX_SIGNING_KEY, or once per clone:
#   git config --local cashflux.signingKey ~/.ssh/cashflux-release.pub
# deploy/droplet/README.md explains how to create the key and install it.
#
# Without --push it stops there and prints the push command, so the commit and
# tag can be checked first. Pushing the tag is what releases: release.yml
# builds ghcr.io/<owner>/cashflux:vX.Y.Z and the droplet deploys it. With
# --push it also publishes a GitHub release for the tag whose notes are the
# version's CHANGELOG section, so every deploy has a release page.
set -euo pipefail

die() { echo "release: $*" >&2; exit 1; }

VERSION="${1:-}"
PUSH="${2:-}"
[[ "${VERSION}" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "usage: tools/release.sh X.Y.Z [--push]"
[ -z "${PUSH}" ] || [ "${PUSH}" = "--push" ] || die "unknown option ${PUSH}"
TAG="v${VERSION}"

cd "$(git rev-parse --show-toplevel)"
VERSION_FILE="internal/version/version.go"

[ "$(git branch --show-current)" = "main" ] || die "releases are cut from main"
[ -z "$(git status --porcelain)" ] || die "the working tree is not clean"
git fetch --quiet origin main --tags
[ "$(git rev-parse HEAD)" = "$(git rev-parse origin/main)" ] || die "main is not the same as origin/main; pull or push first"
! git rev-parse -q --verify "refs/tags/${TAG}" >/dev/null || die "tag ${TAG} already exists"
git ls-remote --exit-code --tags origin "refs/tags/${TAG}" >/dev/null && die "tag ${TAG} already exists on origin"

CURRENT="$(sed -n 's/.*Version = "\(.*\)".*/\1/p' "${VERSION_FILE}")"
[ "$(printf '%s\n%s\n' "${CURRENT}" "${VERSION}" | sort -V | tail -1)" = "${VERSION}" ] && [ "${CURRENT}" != "${VERSION}" ] ||
  die "${VERSION} is not newer than the current ${CURRENT}"

# Checked before anything changes, so a missing key leaves nothing half done.
SIGNING_KEY="${CASHFLUX_SIGNING_KEY:-$(git config --local --type=path cashflux.signingKey || true)}"
[ -n "${SIGNING_KEY}" ] || die "no release signing key is set up, and the droplet refuses unsigned tags.
  Create one as deploy/droplet/README.md describes, then run
    git config --local cashflux.signingKey ~/.ssh/cashflux-release.pub
  or set CASHFLUX_SIGNING_KEY for this run."
SIGNING_KEY="${SIGNING_KEY%.pub}.pub"
ssh-keygen -l -f "${SIGNING_KEY}" >/dev/null 2>&1 || die "${SIGNING_KEY} is not a readable SSH public key"

# sign_tag: create the signed tag, then check it the way the droplet will.
sign_tag() {
  local signers
  git -c gpg.format=ssh -c "user.signingKey=${SIGNING_KEY}" tag -s "${TAG}" -m "CashFlux ${TAG}" || return 1
  signers="$(mktemp)"
  echo "release@cashflux namespaces=\"git\" $(cat "${SIGNING_KEY}")" >"${signers}"
  if ! git -c gpg.ssh.program=ssh-keygen -c "gpg.ssh.allowedSignersFile=${signers}" verify-tag "${TAG}"; then
    rm -f "${signers}"
    git tag -d "${TAG}" >/dev/null
    return 1
  fi
  rm -f "${signers}"
}

TODAY="$(date -u +%Y-%m-%d)"
sed -i.bak "s/Version = \"${CURRENT}\"/Version = \"${VERSION}\"/" "${VERSION_FILE}" && rm -f "${VERSION_FILE}.bak"
grep -q "Version = \"${VERSION}\"" "${VERSION_FILE}" || die "could not update ${VERSION_FILE}"

grep -q '^## \[Unreleased\]$' CHANGELOG.md || die "CHANGELOG.md has no '## [Unreleased]' heading"
sed -i.bak "s/^## \[Unreleased\]$/## [Unreleased]\\
\\
## [${VERSION}] - ${TODAY}/" CHANGELOG.md && rm -f CHANGELOG.md.bak

ENTRY="## ${TODAY} — Release ${TAG}

Cut with \`tools/release.sh\`: ${VERSION_FILE} moves from ${CURRENT} to ${VERSION}, and the CHANGELOG's Unreleased section becomes [${VERSION}]. Pushing the tag builds the image and the droplet's deploy hook moves production to it.
"
DEVLOG_NEW="$(mktemp)"
trap 'rm -f "${DEVLOG_NEW}"' EXIT
FIRST_ENTRY="$(awk '/^## /{print NR; exit}' DEVLOG.md)"
[ -n "${FIRST_ENTRY}" ] || die "DEVLOG.md has no dated entries"
{
  if [ "${FIRST_ENTRY}" -gt 1 ]; then head -n "$((FIRST_ENTRY - 1))" DEVLOG.md; fi
  printf '%s\n' "${ENTRY}"
  tail -n "+${FIRST_ENTRY}" DEVLOG.md
} >"${DEVLOG_NEW}"
mv "${DEVLOG_NEW}" DEVLOG.md

git add "${VERSION_FILE}" CHANGELOG.md DEVLOG.md
git commit --quiet -m "chore: release ${TAG}"
sign_tag || die "the release commit exists but ${TAG} could not be signed. Nothing was pushed.
  Fix the key, then either finish by hand with
    git -c gpg.format=ssh -c user.signingKey=${SIGNING_KEY} tag -s ${TAG} -m 'CashFlux ${TAG}'
  or drop the commit you have not pushed and run this script again."
echo "Committed and tagged ${TAG} at $(git rev-parse --short HEAD)."

# release_notes prints the CHANGELOG section of VERSION without its heading.
release_notes() {
  awk -v head="## [${VERSION}]" 'index($0, head) == 1 {on = 1; next} on && /^## \[/ {exit} on' CHANGELOG.md
}

publish_release() {
  local notes
  notes="$(mktemp)"
  release_notes >"${notes}"
  [ -s "${notes}" ] || echo "No changelog entries." >"${notes}"
  local previous repo
  previous="$(git describe --tags --abbrev=0 --match 'v[0-9]*' "${TAG}^" 2>/dev/null || true)"
  repo="$(gh repo view --json nameWithOwner -q .nameWithOwner)"
  if [ -n "${previous}" ]; then
    printf '\n**Full changelog:** https://github.com/%s/compare/%s...%s\n' "${repo}" "${previous}" "${TAG}" >>"${notes}"
  fi
  gh release create "${TAG}" --verify-tag --title "CashFlux ${TAG}" --notes-file "${notes}"
  rm -f "${notes}"
}

if [ "${PUSH}" = "--push" ]; then
  # Both or neither: release.yml refuses a tag whose commit is not on main.
  git push --atomic origin main "${TAG}"
  publish_release
  echo "Pushed and published. Watch the build: gh run list -w release.yml -L 1"
else
  echo "Check it, then release with: git push --atomic origin main ${TAG} && gh release create ${TAG} --verify-tag --title \"CashFlux ${TAG}\" --notes-file <changelog section>"
fi
