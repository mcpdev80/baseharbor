#!/usr/bin/env bash
set -euo pipefail

if [[ "${1:-}" != --prepare || $# -ne 2 ]]; then
  echo 'Usage: publish-four-part-hotfix.sh --prepare <tag>. Publish through Release · Publish.' >&2
  exit 2
fi
tag="$2"
[[ "$tag" =~ ^v[0-9]+[.][0-9]+[.][0-9]+([.][0-9]+|-[0-9A-Za-z.-]+)?$ ]]

for tool in go git tar sha256sum; do
  command -v "${tool}" >/dev/null 2>&1 || {
    echo "error: ${tool} is required" >&2
    exit 1
  }
done

head_sha="$(git rev-parse HEAD)"

version="${tag#v}"
commit="${head_sha}"
build_date="$(git show -s --format=%cI HEAD)"

rm -rf dist
mkdir -p dist

for os_arch in linux-amd64 linux-arm64 darwin-amd64 darwin-arm64; do
  os="${os_arch%-*}"
  arch="${os_arch#*-}"
  stage="${RUNNER_TEMP:-/tmp}/baseharbor-${os}-${arch}"
  rm -rf "${stage}"
  mkdir -p "${stage}"

  CGO_ENABLED=0 GOOS="${os}" GOARCH="${arch}" go build     -trimpath     -ldflags "-s -w -X main.version=${version} -X main.commit=${commit} -X main.date=${build_date}"     -o "${stage}/baha"     ./cmd/baha

  cp LICENSE README.md CHANGELOG.md docs/man/baha.1 "${stage}/"
  tar -C "${stage}" -czf "dist/baseharbor_${os}_${arch}.tar.gz"     baha baha.1 LICENSE README.md CHANGELOG.md
done

(
  cd dist
  sha256sum baseharbor_linux_amd64.tar.gz baseharbor_linux_arm64.tar.gz \
    baseharbor_darwin_amd64.tar.gz baseharbor_darwin_arm64.tar.gz > checksums.txt
)

(cd dist && sha256sum --strict -c checksums.txt)
