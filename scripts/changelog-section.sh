#!/usr/bin/env bash
# Print the body of one CHANGELOG.md section, without its heading.
#
#   scripts/changelog-section.sh 0.1.0        # the "## [0.1.0] - ..." section
#   scripts/changelog-section.sh Unreleased   # the "## [Unreleased]" section
#
# Prints nothing if the section is missing or empty.
set -euo pipefail

heading=${1:?usage: changelog-section.sh <version|Unreleased>}
file=${2:-CHANGELOG.md}

awk -v want="## [$heading]" '
  index($0, "## [") == 1 {
    if (inside) exit
    if (index($0, want) == 1) { inside = 1; next }
  }
  inside { lines[++n] = $0 }
  END {
    first = 1; while (first <= n && lines[first] ~ /^[[:space:]]*$/) first++
    last = n;  while (last >= first && lines[last] ~ /^[[:space:]]*$/) last--
    for (i = first; i <= last; i++) print lines[i]
  }
' "$file"
