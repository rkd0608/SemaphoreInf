#!/bin/sh
# Build the console and publish it as the semafore.app landing page (the build shows only the
# landing page on that host). Hashed assets are immutable; index.html revalidates.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../../.." && pwd)
bucket=$(terraform -chdir="$here" output -raw site_bucket)
distribution=$(terraform -chdir="$here" output -raw site_distribution_id)
npm run build --prefix "$root/console"
dist="$root/console/dist"
aws s3 sync "$dist/assets" "s3://$bucket/assets" --delete --cache-control "public, max-age=31536000, immutable"
aws s3 sync "$dist" "s3://$bucket" --delete --exclude "assets/*" --exclude "get/*" --cache-control "no-cache"
aws cloudfront create-invalidation --distribution-id "$distribution" --paths "/" "/index.html" >/dev/null
echo "published $dist to s3://$bucket (CloudFront $distribution)"
