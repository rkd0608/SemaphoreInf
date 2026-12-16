#!/bin/sh
# Build, check and publish docs-site/ to docs.semafore.app. Hashed assets are immutable;
# pages and the search index revalidate on every request.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../../.." && pwd)
bucket=$(terraform -chdir="$here" output -raw docs_bucket)
distribution=$(terraform -chdir="$here" output -raw docs_distribution_id)
npm ci --prefix "$root/docs-site"
npm run verify --prefix "$root/docs-site"
dist="$root/docs-site/dist"
aws s3 sync "$dist/_astro" "s3://$bucket/_astro" --delete --cache-control "public, max-age=31536000, immutable"
aws s3 sync "$dist" "s3://$bucket" --delete --exclude "_astro/*" --cache-control "no-cache"
aws cloudfront create-invalidation --distribution-id "$distribution" --paths "/*" >/dev/null
echo "published $dist to s3://$bucket (CloudFront $distribution)"
