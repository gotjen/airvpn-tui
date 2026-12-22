#!/usr/bin/env bash
# Write THIRD_PARTY_LICENSES: the license texts of all code in the binary.
#   dev/licenses.sh     dev/build.sh also starts it.
set -euo pipefail
cd "$(dirname "$0")/.."
go mod download
std=$(go env GOROOT)/src
out=$(mktemp)
trap 'rm -f "$out"' EXIT
fail() { echo "dev/licenses.sh: $*" >&2; exit 1; }

section() { printf '\n%s\n%s\n%s\n\n' "$rule" "$1" "$rule" >> "$out"; }
rule=----------------------------------------

# notice NAME FILE FIRST LAST: a notice from a comment in the Go source.
notice() {
  local body
  body=$(sed -n "\|$3|,\|$4|p" "$std/$2" | sed -E 's|^// ?||; s|^    ? ?||')
  grep -q "$3" <<< "$body" && grep -q "$4" <<< "$body" || fail "the notice in $2 changed"
  section "$1"
  printf '%s\n' "$body" >> "$out"
}

echo "airvpn-tui contains code from these projects." >> "$out"

# Only the packages in the binary, not all of go.mod.
modules=$(go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}}|{{.Dir}}{{end}}{{end}}' . | sort -u)
[ -n "$modules" ] || fail "no modules"
declare -A names
order=()
while IFS='|' read -r name dir; do
  found=
  # Also the licenses of code that a module copied into its packages.
  while read -r file; do
    found=1
    sub=$(dirname "${file#"$dir"/}")
    title=$name
    [ "$sub" = . ] || title="$name, $sub"
    sum=$(sha256sum < "$file")
    [ -n "${names[$sum]:-}" ] || order+=("$sum|$file")
    names[$sum]+="$title"$'\n'
  done < <(
    go list -deps -f '{{if .Module}}{{.Dir}}{{end}}' . | while read -r pkg; do
      case $pkg/ in "$dir"/*) echo "$pkg" ;; esac
    done | cat - <(echo "$dir") | sort -u | while read -r d; do
      find "$d" -maxdepth 1 -type f \( -iname 'licen[sc]e*' -o -iname 'copying*' -o -iname 'notice*' \)
    done | sort -u
  )
  [ -n "$found" ] || fail "no license file in $name"
done <<< "$modules"

for entry in "${order[@]}"; do
  sum=${entry%%|*}
  title=${names[$sum]%$'\n'}
  # Go has the same license text as its golang.org/x modules. Some Go packages have no LICENSE file.
  case $title in *golang.org/x/sys*) title="Go standard library"$'\n'$title go=1 ;; esac
  section "$title"
  cat "${entry#*|}" >> "$out"
done
[ -n "${go:-}" ] || fail "no license text for Go"

notice "Go standard library, runtime (from Inferno)" runtime/memmove_amd64.s 'Copyright © 1994' 'THE SOFTWARE\.$'
notice "Go standard library, math (from FreeBSD msun)" math/sqrt.go 'Copyright (C) 1993' 'is preserved'
notice "Go standard library, math (from FreeBSD msun, exp.go)" math/exp.go 'Copyright (C) 2004' 'is preserved'
notice "Go standard library, math (from Cephes)" math/atan.go 'Cephes Math Library' 'moshier@'
notice "Go standard library, crypto (from fiat-crypto)" crypto/internal/fips140/edwards25519/scalar.go 'Copyright (c) 2015' 'POSSIBILITY OF SUCH DAMAGE'

install -m 644 "$out" THIRD_PARTY_LICENSES
