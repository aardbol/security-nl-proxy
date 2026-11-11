# Changelog

## [Unreleased]

### Added

- Minimal tap-through reader: `/posting/{id}` answers upstream URL shapes
  (host-only URLCheck rewrite), fetch + scrape + sanitize + render per open
  with a 60 s TTL cache and single-flight.
- CI (vet, race tests, golangci-lint, govulncheck, Trivy fs, kubeconform +
  kube-linter on `deploy/`) and image publishing to GHCR (`sha-*` on main,
  `vX.Y.Z` on tags) with build provenance.
- Deploy manifests for UpCloud UKS: Deployment + Service + Traefik Ingress
  with cert-manager for `s.aardbol.dev`.
