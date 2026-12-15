#!/usr/bin/env bash
# Release helper (see RELEASING.md). It never pushes: each step ends by
# printing the exact git push command to run.
#
#   scripts/release.sh prepare 1.2.0      # changelog commit on release/v1.2.0
#   scripts/release.sh tag 1.2.0          # tag main after the release PR merged
#   scripts/release.sh tag 1.2.0-rc.1     # pre-release: tag only, no changelog step
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"

die() { echo "release: $*" >&2; exit 1; }

usage() {
  sed -n '2,8p' "$0" | sed 's/^# \{0,1\}//'
  exit 2
}

[ $# -eq 2 ] || usage
step=$1
version=${2#v}
tag="v$version"

semver='^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$'
[[ "$version" =~ $semver ]] || die "'$version' is not MAJOR.MINOR.PATCH[-prerelease]"
prerelease=false
[[ "$version" == *-* ]] && prerelease=true

# Both steps start from a clean main that matches origin/main.
require_clean_main() {
  [ "$(git branch --show-current)" = "main" ] || die "switch to main first (git switch main)"
  [ -z "$(git status --porcelain)" ] || die "working tree has uncommitted changes"
  git fetch --quiet origin main --tags
  [ "$(git rev-parse HEAD)" = "$(git rev-parse origin/main)" ] ||
    die "main differs from origin/main; run: git pull --ff-only"
  ! git rev-parse -q --verify "refs/tags/$tag" >/dev/null || die "tag $tag already exists"
}

case "$step" in
prepare)
  $prerelease && die "pre-releases skip 'prepare'; run: scripts/release.sh tag $version"
  require_clean_main
  [ -n "$(scripts/changelog-section.sh Unreleased)" ] ||
    die "CHANGELOG.md has nothing under '## [Unreleased]'"
  [ -z "$(scripts/changelog-section.sh "$version")" ] ||
    die "CHANGELOG.md already has a '## [$version]' section"

  branch="release/$tag"
  git switch --quiet -c "$branch"
  today=$(date +%Y-%m-%d)
  awk -v v="$version" -v d="$today" '
    !done && $0 == "## [Unreleased]" { print; print ""; print "## [" v "] - " d; done = 1; next }
    { print }
  ' CHANGELOG.md > CHANGELOG.md.tmp && mv CHANGELOG.md.tmp CHANGELOG.md
  git add CHANGELOG.md
  git commit --quiet -m "release: $tag"

  echo "Created branch $branch with the changelog for $tag:"
  echo
  scripts/changelog-section.sh "$version" | sed 's/^/    /'
  echo
  echo "Next:"
  echo "  1. git push -u origin $branch"
  echo "  2. Open a PR to main, let CI pass, merge it."
  echo "  3. git switch main && git pull --ff-only"
  echo "  4. scripts/release.sh tag $version"
  ;;

tag)
  require_clean_main
  if ! $prerelease; then
    [ -n "$(scripts/changelog-section.sh "$version")" ] ||
      die "CHANGELOG.md on main has no '## [$version]' section; run 'prepare' and merge its PR first"
  fi
  git tag -a "$tag" -m "tinvoice $tag"
  echo "Tagged $(git rev-parse --short HEAD) as $tag."
  echo
  echo "Next: git push origin $tag"
  echo "Then watch the release workflow: gh run watch \$(gh run list -w release -L1 --json databaseId -q '.[0].databaseId')"
  ;;

*)
  usage
  ;;
esac
