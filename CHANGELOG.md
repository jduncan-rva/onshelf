# Changelog

OnShelf cuts automated releases to [GitHub Releases](https://github.com/jduncan-rva/onshelf/releases) and `ghcr.io/jduncan-rva/onshelf` whenever a `dev`-verified build is promoted to `prod`. Releases use deterministic UTC CalVer tags (`vYYYY.MM.DD-<shortsha>`).

Each GitHub Release includes generated release notes, multi-arch (`linux/amd64`, `linux/arm64`) container image tags, and static `CGO_ENABLED=0` binaries with `SHA256SUMS`.
