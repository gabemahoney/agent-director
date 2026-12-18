#!/usr/bin/env bash
# Assemble an offline box payload without executing or rebuilding its binaries.
# Run inside the repository; input/output paths are relative to the caller.
# Usage: prepare-box-kit.sh <full-commit> <binaries-dir> <candidate.tgz> <new-out-dir>
# The output is published only after every required input has been copied and
# hashed. Existing output paths are refused; failures leave no partial kit.
set -euo pipefail

refuse() {
    printf 'prepare-box-kit.sh: %s\n' "$*" >&2
    exit 2
}

[[ $# -eq 4 ]] || refuse 'usage: prepare-box-kit.sh <full-commit> <binaries-dir> <candidate.tgz> <new-out-dir>'
commit="$1" binaries="$2" tarball="$3" out="$4"
[[ "$commit" =~ ^[0-9a-f]{40}$ ]] || refuse 'candidate must be a full 40-character lowercase commit id'
for tool in git tar cp chmod mktemp mv; do
    command -v "$tool" >/dev/null 2>&1 || refuse "required tool is missing: $tool"
done
if command -v sha256sum >/dev/null 2>&1; then
    hash_cmd=(sha256sum)
elif command -v shasum >/dev/null 2>&1; then
    hash_cmd=(shasum -a 256)
else
    refuse 'required SHA-256 tool is missing (sha256sum or shasum)'
fi

repo="$(git rev-parse --show-toplevel)" || refuse 'not inside a git working tree'
rgit() { git -C "$repo" "$@"; }
[[ "$(rgit cat-file -t "$commit" 2>/dev/null)" == commit ]] || refuse "candidate commit is missing: $commit"
installer=skills/install-agent-director/install.sh
schedule=skills/install-agent-director/schedule
schedule_files=(agent-director.cron agent-director-find-missing.service agent-director-find-missing.timer
                agent-director-expire.service agent-director-expire.timer)
paths=("$installer")
for name in "${schedule_files[@]}"; do
    paths+=("$schedule/$name")
done
for path in "${paths[@]}"; do
    [[ "$(rgit cat-file -t "$commit:$path" 2>/dev/null)" == blob ]] || refuse "candidate is missing required file: $path"
done

assets=()
for platform in linux-amd64 linux-arm64 darwin-arm64; do
    for binary in agent-director agent-director-admin; do
        asset="$binary-$platform"
        [[ -f "$binaries/$asset" && -r "$binaries/$asset" && -s "$binaries/$asset" && ! -L "$binaries/$asset" ]] ||
            refuse "required binary is missing, empty or unreadable: $binaries/$asset"
        assets+=("$asset")
    done
done
[[ -f "$tarball" && -r "$tarball" && -s "$tarball" && ! -L "$tarball" ]] || refuse "candidate tarball is missing, empty or unreadable: $tarball"
tarball_name="${tarball##*/}"
[[ "$tarball_name" =~ ^[a-zA-Z0-9][a-zA-Z0-9._-]*\.tgz$ ]] || refuse 'tarball filename must be a simple .tgz name (letters, digits, dots, underscores or hyphens)'
[[ ! -e "$out" && ! -L "$out" ]] || refuse "output path already exists: $out"
parent="$(dirname -- "$out")"
[[ -d "$parent" ]] || refuse "output parent directory is missing: $parent"

# Stage beside the destination so the final directory rename stays on one
# filesystem. Cleanup only ever removes this run's private staging directory.
work="$(mktemp -d "$parent/.box-kit.XXXXXX")"
trap 'rm -rf -- "$work"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP
mkdir -- "$work/source" "$work/kit"
rgit archive --format=tar "$commit" -- "${paths[@]}" | tar -xf - -C "$work/source"
mkdir -- "$work/kit/schedule"
for path in "${paths[@]}"; do
    [[ -f "$work/source/$path" && -s "$work/source/$path" && ! -L "$work/source/$path" ]] || refuse "candidate has no regular, nonempty file: $path"
done
cp -- "$work/source/$installer" "$work/kit/install.sh"
for name in "${schedule_files[@]}"; do
    cp -- "$work/source/$schedule/$name" "$work/kit/schedule/$name"
done
for asset in "${assets[@]}"; do
    cp -- "$binaries/$asset" "$work/kit/$asset"
    chmod 0755 "$work/kit/$asset"
done
cp -- "$tarball" "$work/kit/$tarball_name"
(
    cd -- "$work/kit"
    "${hash_cmd[@]}" "${assets[@]}" "$tarball_name" install.sh schedule/* >SHA256SUMS
)
[[ ! -e "$out" && ! -L "$out" ]] || refuse "output path appeared while assembling: $out"
mv -- "$work/kit" "$out"
printf 'prepare-box-kit.sh: wrote %s (verify SHA256SUMS before installing)\n' "$out"
