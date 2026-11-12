# Changelog

## [Unreleased]

### Added

- Minimal tap-through reader: `/posting/{id}` answers upstream URL shapes
  (host-only URLCheck rewrite), fetch + scrape + sanitize + render per open
  with a 60 s TTL cache and single-flight.
- CI (vet, race tests, golangci-lint, govulncheck, Trivy fs) and image
  publishing to GHCR (`sha-*` on main, `vX.Y.Z` on tags), Trivy-scanned.
  Build attestation is omitted: GitHub attestations require a public
  user-owned repo and this one is private.

### Changed

- Bump Go to 1.27.4 (stdlib `net/http` MaxBytesReader race, GO-2026-6859) and
  pin the image builder to `golang:1.27.4-alpine`.
- Cluster deployment moved to GitOps in `aardbol/k8s-tools` (Argo CD
  Application + Dependabot image-tag bumps); the in-repo `deploy/` manifests
  and the CI manifest-validation job were removed.
