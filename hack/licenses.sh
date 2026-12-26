#!/usr/bin/env bash
# Collects the licence, notice and patent files of everything compiled into the
# controller, for the image to carry: licenses.sh OUTPUT_DIRECTORY
#
# For each package, the files are looked for in its directory and in those
# above it, up to the root of its module. Fails if a module has no licence.
set -euo pipefail
[ $# -eq 1 ] || { echo "usage: $0 OUTPUT_DIRECTORY" >&2; exit 2; }
mkdir -p "$1"
out=$(cd "$1" && pwd)
cd "$(dirname "$0")/.."
shopt -s nullglob nocaseglob

# As the Dockerfile builds it: for the platform this runs on, without cgo.
list=$(CGO_ENABLED=0 go list -deps \
  -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Dir}} {{$.Dir}}{{end}}{{end}}' ./cmd/controller | sort -u)
[ -n "$list" ] || { echo "no modules found" >&2; exit 1; }

while read -r module root dir; do
  while :; do
    for file in "$dir"/{licen[sc]e,notice,copying,patents}*; do
      # Go files such as license.go are code.
      [[ -f $file && $file != *.go ]] || continue
      to=$out/$module${dir#"$root"}
      mkdir -p "$to"
      install -m 644 "$file" "$to/"
    done
    [ "$dir" != "$root" ] || break
    dir=$(dirname "$dir")
  done
done <<<"$list"

missing=0
while read -r module; do
  found=("$out/$module"/{licen[sc]e,copying}*)
  [ "${#found[@]}" -gt 0 ] || { echo "no licence found for $module" >&2; missing=1; }
done < <(cut -d' ' -f1 <<<"$list" | sort -u)
[ "$missing" -eq 0 ] || exit 1

# Go's runtime and standard library are compiled in too.
mkdir -p "$out/go"
goroot=$(go env GOROOT)
install -m 644 "$goroot/LICENSE" "$goroot"/PATENTS* "$out/go/"
echo "licences of $(cut -d' ' -f1 <<<"$list" | sort -u | wc -l) modules and of Go are in $out"
