#!/usr/bin/env bash
# Build a local amd64 lab image. Keep the download cache outside the Docker context.
set -euo pipefail
cd "$(dirname "$0")"
mkdir -p .cache/bin
cd .cache
server=rustfs-linux-x86_64-musl-v1.1.0.zip
cli=rustfs-cli-linux-amd64-v0.1.40.tar.gz
fetch() {
  if [[ ! -s "$1" ]]; then
    curl -fLsS --retry 3 "https://github.com/rustfs/$2/releases/download/$3/$1" -o "$1.part"
    mv "$1.part" "$1"
  fi
  echo "$4  $1" | sha256sum -c -
}
fetch "$server" rustfs 1.1.0 13774255d281bd54e0b8d44c63dc9e6923b64fe347eedfd23a2177733a108018
fetch "$cli" cli v0.1.40 3cf9eb5216626f9600a51daecadb068af311adf466efcf95eb115b1bf0c78e85
unzip -oq "$server" rustfs -d bin
tar -xzf "$cli" -C bin rc
tag=lgtm/rustfs:1.1.0-rc0.1.40
docker build -t "$tag" -f ../Dockerfile bin
kind load docker-image "$tag" --name "${1:-kind-cluster}"
