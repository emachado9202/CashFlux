#!/usr/bin/env bash
# Cut a CashFlux release: tools/release.sh 1.20.0 [--push]
#
# On a clean, up-to-date main it:
#   1. sets internal/version/version.go to the new version (release.yml refuses
#      a tag that disagrees with it),
#   2. turns CHANGELOG.md's "Unreleased" section into "[X.Y.Z] - today" under a
#      fresh empty "Unreleased", and adds a DEVLOG entry,
#   3. commits "chore: release vX.Y.Z" and creates the annotated tag vX.Y.Z.
#
# Without --push it stops there and prints the push command, so the commit and
# tag can be checked first. Pushing the tag is what releases: release.yml
# builds ghcr.io/<owner>/cashflux:vX.Y.Z and the droplet deploys it.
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
git tag -a "${TAG}" -m "CashFlux ${TAG}"
echo "Committed and tagged ${TAG} at $(git rev-parse --short HEAD)."

if [ "${PUSH}" = "--push" ]; then
  git push origin main "${TAG}"
  echo "Pushed. Watch the build: gh run list -w release.yml -L 1"
else
  echo "Check it, then release with: git push origin main ${TAG}"
fi
