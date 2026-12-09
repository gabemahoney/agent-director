#!/usr/bin/env bash
# gate:        preflight.invariant-no-custom-build-tags
# checks:      every //go:build tag identifier in the repo is a standard Go
#              toolchain build constraint; boolean operators &&/||/! are
#              expression syntax, not identifiers
# pass:        silent exit 0
# fail:        one SR-14 JSON line per unrecognized identifier, exit 1
#
# Standard identifiers allowed:
#   OS/arch: all KnownOS/KnownArch in Go's internal/syslist/syslist.go, including
#            historical targets (not only active `go tool dist list` ports)
#   misc:  cgo unix ignore race msan asan gc gccgo boringcrypto
#   ver:   go1.N or go1.N.M  (e.g. go1.21, go1.21.0)
#   features/experiments: exact tags defined by Go 1.27.3's internal/buildcfg
#               and lowercased Flags fields in internal/goexperiment/flags.go;
#               namespace prefixes alone do not permit a tag

set -euo pipefail

GATE_LIB="$(cd "$(dirname "$0")/../lib" && pwd)"
# shellcheck source=../lib/emit-diagnostic.sh
source "${GATE_LIB}/emit-diagnostic.sh"

REPO_ROOT="$(git rev-parse --show-toplevel)"

# Keep these in sync with internal/syslist/syslist.go in the sandbox's Go toolchain.
GOOS_RE='aix|android|darwin|dragonfly|freebsd|hurd|illumos|ios|js|linux|nacl|netbsd|openbsd|plan9|solaris|wasip1|windows|zos'
GOARCH_RE='386|amd64|amd64p32|arm|armbe|arm64|arm64be|loong64|mips|mipsle|mips64|mips64le|mips64p32|mips64p32le|ppc|ppc64|ppc64le|riscv|riscv64|s390|s390x|sparc|sparc64|wasm'
ALLOWED_RE="^(${GOOS_RE}|${GOARCH_RE}|cgo|unix|ignore|race|msan|asan|gc|gccgo|boringcrypto)$"

# Exact toolchain-defined members, not open namespaces. Recheck both lists
# against internal/buildcfg and internal/goexperiment when updating Go.
FEATURE_TAGS='386.387|386.sse2|amd64.v1|amd64.v2|amd64.v3|amd64.v4|arm.5|arm.6|arm.7|arm64.v8.0|arm64.v8.1|arm64.v8.2|arm64.v8.3|arm64.v8.4|arm64.v8.5|arm64.v8.6|arm64.v8.7|arm64.v8.8|arm64.v8.9|arm64.v9.0|arm64.v9.1|arm64.v9.2|arm64.v9.3|arm64.v9.4|arm64.v9.5|mips.hardfloat|mips.softfloat|mipsle.hardfloat|mipsle.softfloat|mips64.hardfloat|mips64.softfloat|mips64le.hardfloat|mips64le.softfloat|ppc64.power8|ppc64.power9|ppc64.power10|ppc64le.power8|ppc64le.power9|ppc64le.power10|riscv64.rva20u64|riscv64.rva22u64|riscv64.rva23u64|wasm.satconv|wasm.signext'
EXPERIMENT_TAGS='goexperiment.fieldtrack|goexperiment.preemptibleloops|goexperiment.staticlockranking|goexperiment.boringcrypto|goexperiment.regabiwrappers|goexperiment.regabiargs|goexperiment.heapminimum512kib|goexperiment.arenas|goexperiment.cgocheck2|goexperiment.loopvar|goexperiment.newinliner|goexperiment.dwarf5|goexperiment.jsonv2|goexperiment.greenteagc|goexperiment.randomizedheapbase64|goexperiment.runtimefreegc|goexperiment.sizespecializedmalloc|goexperiment.simd|goexperiment.runtimesecret|goexperiment.mapsplitgroup'

# go1.N or go1.N.M
GOVER_RE='^go1\.[0-9]+(\.[0-9]+)?$'

FAILED=0

# git grep exits 1 when no matches; that is not an error here.
while IFS= read -r match; do
  # match format:  path/to/file.go:LINE://go:build <expr>
  fileloc="${match%%://go:build*}"
  expr="${match#*://go:build }"

  # Strip boolean operators and punctuation to isolate bare identifiers.
  # Handles: && || ! ( ) and any stray commas.
  idents="$(printf '%s' "$expr" | sed 's/[()!,]/ /g; s/&&/ /g; s/||/ /g')"

  for ident in $idents; do
    [ -z "$ident" ] && continue

    if printf '%s' "$ident" | grep -qE "$GOVER_RE"; then
      continue
    fi
    if printf '%s' "$ident" | grep -qE "$ALLOWED_RE"; then
      continue
    fi
    case "|${FEATURE_TAGS}|${EXPERIMENT_TAGS}|" in
      *"|${ident}|"*) continue ;;
    esac

    # Unrecognized identifier — emit SR-14 diagnostic.
    emit_diagnostic \
      "preflight.invariant-no-custom-build-tags" \
      "$fileloc" \
      "unrecognized build-tag identifier '${ident}' in ${fileloc}" \
      "Remove or replace '${ident}'. Only defined Go toolchain constraints (known OS/arch, cgo, unix, ignore, go1.N[.M], race/msan/asan, gc/gccgo, boringcrypto, exact Go 1.27.3 experiment and architecture feature tags) are permitted."
    FAILED=1
  done
done < <(git -C "$REPO_ROOT" grep -nE '^//go:build [^ ]' -- '*.go' 2>/dev/null || true)

[ "$FAILED" -eq 0 ] || exit 1
