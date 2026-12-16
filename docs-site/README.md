# docs.semafore.app

The Semafore docs site: Astro + MDX, built to static HTML with a Pagefind search index.

```bash
npm ci
npm run dev       # http://localhost:4321
npm run verify    # build, index for search, then check links, placeholders, demo data and the sidebar
npm run generate  # rewrite src/generated from the code (CLI help, app.json schema, error codes)
```

Rules for pages:

- Facts come from this repository. Reference pages (`/cli`, `/app-json/reference`, `/errors`) are
  generated: `go test ./cmd/sema-app -run TestDocsReferenceInSync` fails when `src/generated` is stale.
- Code samples are the tested files themselves, shown with `<CodeFile path="..." />`.
- `/api` must list every customer route `pkg/appapi` registers; `pkg/appapi/docs_routes_test.go` checks it.
- Every Model APIs page starts with `<Soon />`: the product is not available yet.
- The sidebar lives in `src/nav.ts`; the check fails on a page missing from it or an entry without a page.

Publish with `AWS_PROFILE=<profile> infra/terraform/dns/deploy-docs.sh` (hosting: `infra/terraform/dns/docs.tf`).

The site makes no third-party requests: fonts are bundled and search runs on the static index.
