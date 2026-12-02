#!/usr/bin/env bash
# Publish a CLI release to get.semafore.app (the site bucket's get/ prefix).
#
#   tools/build_cli_release.py vX.Y.Z --download-url https://get.semafore.app \
#     --api-url https://api.semafore.app --latest --output dist/cli-release
#   infra/terraform/dns/publish-cli.sh dist/cli-release vX.Y.Z
#
# Versioned files are immutable; /install and /latest are revalidated on every request.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
out=${1:?release output directory}
version=${2:?version such as v0.1.0}
release="$out/$version"
for f in "$out/install" "$out/latest" "$release/SHA256SUMS" "$release/install.sh"; do
  [ -f "$f" ] || { echo "publish-cli: missing $f" >&2; exit 1; }
done
[ "$(tr -d ' \r\n' <"$out/latest")" = "$version" ] || { echo "publish-cli: $out/latest does not name $version" >&2; exit 1; }
(cd "$release" && shasum -a 256 -c SHA256SUMS >/dev/null) || { echo "publish-cli: checksums do not match" >&2; exit 1; }

bucket=$(terraform -chdir="$here" output -raw site_bucket)
distribution=$(terraform -chdir="$here" output -raw site_distribution_id)
prefix="s3://$bucket/get"

if aws s3 ls "$prefix/$version/SHA256SUMS" >/dev/null 2>&1; then
  echo "publish-cli: $version is already published; releases are immutable" >&2
  exit 1
fi
immutable="public, max-age=31536000, immutable"
for f in "$release"/sema-app-"$version"-*; do
  aws s3 cp --only-show-errors "$f" "$prefix/$version/$(basename "$f")" \
    --content-type application/octet-stream --cache-control "$immutable"
done
aws s3 cp --only-show-errors "$release/SHA256SUMS" "$prefix/$version/SHA256SUMS" --content-type "text/plain; charset=utf-8" --cache-control "$immutable"
aws s3 cp --only-show-errors "$release/install.sh" "$prefix/$version/install.sh" --content-type "text/plain; charset=utf-8" --cache-control "$immutable"
# Point /latest and /install at the release only after its files are in place.
aws s3 cp --only-show-errors "$out/install" "$prefix/install" --content-type "text/plain; charset=utf-8" --cache-control "no-cache"
aws s3 cp --only-show-errors "$out/latest" "$prefix/latest" --content-type "text/plain; charset=utf-8" --cache-control "no-cache"
aws cloudfront create-invalidation --distribution-id "$distribution" --paths /get/install /get/latest >/dev/null
echo "published $version to https://get.semafore.app"
