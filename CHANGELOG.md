# Changelog

All notable changes to computah are documented here. GoReleaser generates
detailed release notes from Conventional Commits. This file tracks the
higher-level history.

The format is based on [Keep a Changelog](https://keepachangelog.com/).

## [Unreleased]

### Added
- CI gates for `go mod tidy -diff`, shuffled race tests, per-package coverage
  floors, and job timeouts.
- OAuth 2.1 browser login for HTTP MCP servers. `computah mcp login <name>`
  uses PKCE and a loopback callback, and stores refreshable credentials under
  `~/.agent/mcp-oauth/`. `mcp status`, `mcp logout`, and `doctor` expose local
  credential state without token material.
- Explicit HTTP MCP authentication modes: `api_key`, `oauth`, and `none`.
  Existing token configurations retain their behavior when `auth` is omitted.
- Release verification that requires CI and CodeQL success on the exact
  release commit before the manual approval gate.
- Release proposals report the bump type, the commits that caused it, and an
  explicit no-release reason.
- A `dry_run` input for `prepare-release` previews a release without approval
  or tagging.
- A PR-title check enforces Conventional Commit prefixes so squash merges
  produce release-worthy commits.
- SBOM archives and build provenance attestations for release artifacts.
- `make doctor` target that reports stale worktrees and backup files.
- A weekly maintenance workflow runs every fuzz target and a snapshot
  release. The snapshot job smoke-tests the container image.
- `scripts/smoke-image.sh` verifies the image runs as a non-root user and
  can run `bash`, `git`, and CA certificate operations.
- Image provenance attestations cover the GHCR image manifest.
- The container image includes `bash`, `git`, and CA certificates. It runs
  as uid 1001 and uses `dockers_v2` multi-arch builds.
- Release tooling uses `go.mod` tool directives for `svu`, `actionlint`,
  and `govulncheck`. Workflows pin actions to full commit SHAs.

### Changed
- `prepare-release` starts after CI succeeds on `live`. It uses the
  workflow run SHA and refuses to tag when `live` moves during approval.
- Tag pushes use an SSH deploy key instead of a long-lived personal token.
- The release workflow builds and smoke-tests the image before GoReleaser
  publishes the GitHub Release. GoReleaser no longer pushes the image.
- Coverage floors include `tui`, `tools_ext`, and `md`.
- Pinned svu v3.4.4 and GoReleaser v2.20.7. Removed release-time `go mod tidy`.
- Release binaries use `-trimpath`.
- Release changelogs use short SHAs and anchored Conventional Commit group
  patterns.
- **Breaking:** MCP and command tools require approval unless config names
  them in `auto_approve_tools`.
- **Breaking:** `allow.txt` entries match one exact command by default. Add a
  trailing `*` for a prefix rule. Rules created by interactive approval are
  scoped to the approved working directory.
- MCP server annotations and command-tool manifest `read_only` fields no
  longer grant privileges. Use `read_only_tools` for plan-mode access and
  `auto_approve_tools` to skip prompts.

### Fixed
- Release proposals no longer use full commit SHAs in generated notes and no
  longer misclassify commits that mention a release type in their subject.
- Unsafe prefix rules no longer auto-approve `rg --pre`, `rg --hostname-bin`,
  `tree -o`, or `file` options that load magic files.
- Repository command tools require explicit trust. Manifest changes revoke
  that trust.

## [0.7.0] - 2026-12-23

### Added
- Unified CLI, WebUI, and context-v2 input handling.

## [0.6.0] - 2026-12-22

### Added
- Phase 3 correctness and performance improvements.

## [0.5.0] - 2026-12-22

### Changed
- Unified frontend lifecycle under `SessionController`.

## [0.4.5] - 2026-12-21

### Fixed
- Runtime lifecycle and session safety hardening.

## [0.4.4] - 2026-12-21

### Fixed
- Phase 0 dashboard and tool attack paths.

## [0.4.3] - 2026-12-21

### Fixed
- Duplicate system prompt and inconsistent session resume messages.

## [0.4.2] - 2026-10-21

### Added
- Phase 1 stability and security hardening.
- Manual approval gate for release tagging.

### Fixed
- CSI parsing, test calls, and HTML format verbs.
- Command injection through the git tools.
- Log injection through user-controlled paths.

## [0.4.1] - 2026-09-11

### Fixed
- `LogSafe` now uses a CodeQL-recognized sanitizer.

## [0.4.0] - 2026-09-11

### Changed
- Restructured the agent into focused event, error, and config modules.
- `--tui` is a standalone global flag. The dashboard is web-only.

## [0.3.0] - 2026-08-23

### Added
- Documentation for `config.json`, hooks, and MCP setup.
- `config.example.json`.

## [0.2.0] - 2026-08-23

### Added
- Authenticated OpenAI-compatible endpoints via `api_key` and
  `COMPUTAH_API_KEY`.
- Session browsing, transcript views, and colored diff blocks in the
  dashboard.
- Semantic `git_log`, `git_blame`, and `git_show` tools.
- Distilled `go test` failures through the `run_tests` tool.
- Separate `fast_model` and `plan_model` routing.
- Estimated session cost in `/stats`.
- Role-aware MCP `prefer_hint` and podman-sandbox-runner integration notes.

### Changed
- Restructured the flat `package main` into `core`, `agent`, `md`, `tui`,
  `web`, `tools_ext`, and `cmd` packages.
- Added a Cobra/Viper CLI surface: `run`, `exec`, `eval`, `dashboard`, and
  `version`.
- Canonical event presentation across CLI, TUI, and dashboard.

### Fixed
- Git tools use argv execution instead of a shell.
- `ConfinePath` handles new target directories and symlink-aware containment.

## [0.1.0] - 2026-08-23

### Added
- Initial release.
- MIT license, CI (build, test, vet, lint), GoReleaser multi-arch binaries,
  and a GHCR container image.

[Unreleased]: https://github.com/davasorus/computah/compare/v0.7.0...HEAD
[0.7.0]: https://github.com/davasorus/computah/compare/v0.6.0...v0.7.0
[0.6.0]: https://github.com/davasorus/computah/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/davasorus/computah/compare/v0.4.5...v0.5.0
[0.4.5]: https://github.com/davasorus/computah/compare/v0.4.4...v0.4.5
[0.4.4]: https://github.com/davasorus/computah/compare/v0.4.3...v0.4.4
[0.4.3]: https://github.com/davasorus/computah/compare/v0.4.2...v0.4.3
[0.4.2]: https://github.com/davasorus/computah/compare/v0.4.1...v0.4.2
[0.4.1]: https://github.com/davasorus/computah/compare/v0.4.0...v0.4.1
[0.4.0]: https://github.com/davasorus/computah/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/davasorus/computah/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/davasorus/computah/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/davasorus/computah/releases/tag/v0.1.0
