Write all code, comments, commit messages, and documentation in English.

## Layout

Two languages, one repo:

- **Go** at the root — the `eff` binary (`main.go`, `internal/`). How it is
  built, package by package: `docs/internal/cli-architecture.md`. Read it
  before changing discovery, build or deploy.
- **TypeScript** in the pnpm workspace — `packages/effortless-aws` (the
  runtime package handlers import: `define*`, the `wrap-*` runtime), `docs/`
  (the Astro site), `integration/` (vitest against deployed resources),
  `npm/` (the launcher package that carries the binary).

The public `define*` API lives in the runtime package; the binary reads it
statically and never changes its shape. Handler config options are read as
literals (`internal/discover`) — a new option is a literal in the user's
code, not a computed value.

## Commands

- Go: `go vet ./...`, `gofmt -l main.go internal`, `go test ./...`,
  `go build -o bin/eff .`. Try a change against `integration/` with
  `cd integration && ../bin/eff deploy --dry-run` (no AWS) or `eff build`.
- TypeScript: `pnpm typecheck`, `pnpm test`, `pnpm build`. Install dev
  dependencies into the specific package (`pnpm add -D <pkg> --filter
  <package-name>`), shared versions through the `catalog:` in
  `pnpm-workspace.yaml`.
- The integration suite needs real AWS credentials: `pnpm test:integration`.

## Rules

- AWS calls go through `internal/aws` only; every resource a handler type
  creates is listed in `internal/deploy/registry.go`, or cleanup misses it.
- Code conventions for the runtime package and tests load from
  `.claude/rules/` when you touch matching files.
- Do NOT modify `CHANGELOG.md` files.

## Releases

A `v*` tag releases everything at that version (binary, Homebrew cask,
deb/rpm, the npm launcher `@effortless-aws/cli`, the runtime package
`effortless-aws`): `.github/workflows/release.yml`. Do not bump versions in
`package.json` by hand — the workflow sets them from the tag.

## Agents

- Running tests and typechecks → `test-runner`
- Writing missing tests after code changes → `test-writer`
- Scaffolding new `define*` handler types → `handler-scaffold`
- Reviewing branch diff against main → `review`
