# security-nl-proxy

A personal, read-only mobile reading proxy for [security.nl](https://www.security.nl).

security.nl has no mobile layout: every page ships `<meta name="viewport"
content="width=1025">`. This service answers the same URL shapes upstream uses,
so a host-only rewrite in [URLCheck](https://urlcheck.app) (Android) —
`www.security.nl` → `s.aardbol.dev` — turns every tap on an RSS item into a
phone-width page: title, date, author, article and all comments, fetched fresh
at open time (within a 60 s TTL). No JavaScript on the rendered page, no
tracking, nothing about the reader is logged.

## How it works

- `GET /posting/{id}[/{slug}][?query]` — fetch `https://www.security.nl/posting/{id}`,
  extract article + comments server-side (they are fully server-rendered),
  sanitize through a tag/attribute allowlist, render one template. Slugs and
  queries are ignored; the numeric id decides everything.
- Internal article links (`/posting/...`) are kept proxy-relative, so browsing
  stays on the rewrite; images load directly from the upstream host.
- Upstream trouble or markup drift renders an honest Dutch notice with a link
  to the original — status 200, so the tap always shows something.
- The whole surface is read-only (anything but GET/HEAD is 405), self-fetched
  resources are pinned by CSP, and `robots.txt`/`X-Robots-Tag` keep it out of
  search engines: this republishes one site's words for exactly one reader.

## Running

```
make build && ./bin/proxy
# or
make smoke     # build, run locally, curl a real posting
make live      # extractor against the real site (manual, polite)
```

Environment: `ADDR`, `UPSTREAM_BASE_URL` (default `https://www.security.nl`),
`CACHE_TTL` (default `60s`), `CACHE_MAX_KB`, `FETCH_CONCURRENCY`, `USER_AGENT`.

## Deploy

Deployment is GitOps: the cluster manifests live in
[`aardbol/k8s-tools`](https://github.com/aardbol/k8s-tools) under
`security-nl-proxy/`, managed by an Argo CD Application (`apps/security-nl-proxy.yaml`).
This repo only builds and publishes the image to GHCR via the `image` workflow
(`sha-*` on main, `vX.Y.Z` on tags); Dependabot in k8s-tools opens bump PRs for
new tags, and merging one lets Argo roll the Deployment. Nothing here is applied
with `kubectl` by hand.

## Design notes

- `internal/source` is the only network-touching package: it talks to exactly
  one host, checks landing URLs, retries once on transient failures and caps
  response size — a malformed upstream can never turn this into an open proxy.
- `internal/scrape` lifts the article islands from the noise-laden upstream
  page; fixtures captured from the live site (0/6/52 comments) pin its tests.
- `internal/sanitize` is the security boundary: comment bodies are
  attacker-influenced text rendered on our origin. Allowlist over everything;
  fuzzed. The `sanitize.Result` type boundary is what lets `render` treat its
  input as trusted HTML.
- Deliberately *not* here: pollers, feeds, durable indexes, comment posting,
  auth. The first scope had them; the rewrite dropped them. One reader, one
  tap, one page.
