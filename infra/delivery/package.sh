#!/usr/bin/env bash
set -euo pipefail

case "${COMPONENT:?}" in
  frontend|backend|cli) ;;
  *) echo "Unknown release component" >&2; exit 2 ;;
esac
[[ "${SOURCE_COMMIT:?}" =~ ^[a-f0-9]{40}$ ]] ||
  { echo "Expected the source action's commit SHA" >&2; exit 2; }
mkdir release
export GOTOOLCHAIN=go1.25.0 CGO_ENABLED=0

if [[ "$COMPONENT" == frontend || "$COMPONENT" == backend ]]; then
  npm ci --prefix console
  npm run build --prefix console
fi

case "$COMPONENT" in
  frontend)
    npm test --prefix console
    mv console/dist release/site
    ;;
  backend)
    CGO_ENABLED=1 go test -tags console ./cmd/sema-app ./pkg/appapi ./pkg/webconsole
    GOOS=linux GOARCH=amd64 go build -mod=readonly -trimpath -buildvcs=false \
      -tags console -o release/sema-linux ./cmd/sema-app
    cp -R infra/migrations release/migrations
    ;;
  cli)
    : "${RELEASE_VERSION:?}" "${API_URL:?}" "${DOWNLOAD_URL:?}"
    python3 tools/build_cli_release.py "$RELEASE_VERSION" --output release/downloads \
      --api-url "$API_URL" --download-url "$DOWNLOAD_URL" --latest
    (cd "release/downloads/$RELEASE_VERSION" && sha256sum --check SHA256SUMS &&
      "./sema-app-$RELEASE_VERSION-linux-amd64" version)
    ;;
esac

printf '%s\n' "$SOURCE_COMMIT" > release/commit.txt
printf '%s\n' "$COMPONENT" > release/component.txt
(cd release && find . -type f ! -path './SHA256SUMS' -print0 |
  sort -z | xargs -0 sha256sum > SHA256SUMS)
