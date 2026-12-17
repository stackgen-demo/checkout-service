#!/usr/bin/env bash
# Checks that Go and the libraries are at or above the fixed versions.
# Run from the repo root. Prints one line per package; prints
# fixed-versions-ok only when all pass, and exits non-zero otherwise.
set -u

# "a >= b" for dotted versions (leading v ignored, pre-release suffix ignored)
ver_ge() {
  local a=${1#v} b=${2#v}
  a=${a%%[-+]*}; b=${b%%[-+]*}
  [ "$(printf '%s\n%s\n' "$b" "$a" | sort -V | head -n1)" = "$b" ]
}

fail=0

# Go line in go.mod: 1.26.x with x >= 11, or >= 1.27.4
gov=$(awk '/^go /{print $2; exit}' go.mod)
ok=0
case "$gov" in
  1.26.*) ver_ge "$gov" 1.26.11 && ok=1 ;;
  *)      ver_ge "$gov" 1.27.4 && ok=1 ;;
esac
if [ "$ok" = 1 ]; then s=ok; else s=FAIL; fail=1; fi
echo "go (go.mod): installed $gov, minimum 1.26.11 (1.26 line) or 1.27.4 [$s]"

check() {
  local mod=$1 min=$2 have
  have=$(go list -m -f '{{.Version}}' "$mod" 2>/dev/null)
  if [ -n "$have" ] && ver_ge "$have" "$min"; then s=ok; else s=FAIL; fail=1; fi
  echo "$mod: installed ${have:-missing}, minimum $min [$s]"
}

check golang.org/x/crypto v0.52.0
check golang.org/x/net v0.60.0
check golang.org/x/text v0.39.0
check google.golang.org/grpc v1.86.0
check github.com/klauspost/compress v1.20.2
check github.com/open-feature/flagd/core v0.19.3
check github.com/open-feature/go-sdk-contrib/providers/flagd v0.8.1
check go.opentelemetry.io/otel/sdk v1.43.0
check go.opentelemetry.io/otel/exporters/otlp/otlptrace v1.48.0
check go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc v1.48.0
check go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc v1.48.0
check go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc v0.24.0

if [ "$fail" = 0 ]; then
  echo fixed-versions-ok
else
  exit 1
fi
