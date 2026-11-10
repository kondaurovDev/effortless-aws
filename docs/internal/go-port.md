# Go port of the CLI — status and what comes next

Written 2026-11-09, when the port was finished in code but not yet run
against AWS. Read this to pick the work up; how the result is built is in
[`cli-architecture.md`](./cli-architecture.md).

## What we wanted

The TypeScript CLI (`@effortless-aws/cli`, Effect + ts-morph + the AWS SDK,
~13k hand-written lines plus ~20k generated clients) worked, but:

- installing it meant Node plus a dependency tree per project;
- startup was a second of SDK loading before anything happened;
- a long-term idea is to position the framework as a harness for coding
  agents and to add handler languages beyond TypeScript (Python first).

So: one native binary distributed like procdeck (Homebrew tap, `install.sh`,
an npm launcher carrying platform binaries), the engine ported to Go, the
public `define*` API of the runtime package untouched, and the language
boundary drawn where a second language can plug in.

Decisions taken along the way, with the reasoning:

| Decision | Why |
|---|---|
| Go, not Rust | esbuild is a Go library; procdeck's release pipeline is Go; the parser exists in Go (typescript-go). |
| Parser: typescript-go via `buke/typescript-go-internal` mirror | Microsoft keeps the parser under `internal/`; the mirror re-exports it. Same AST as tsc, so `extract.ts` ported almost line by line. Switch to the official API once it is stable. |
| Config is JSON (`effortless.jsonc` + `schema.json`) | The TS config held four static fields; executing TS from Go (goja) was not worth it. `defineConfig` removed from the runtime package. |
| The language boundary is the manifest | The engine consumes only what `eff discover --json` prints. Python later produces the same manifest at runtime through its SDK; no second parser in Go. |
| No MCP server in the CLI | As in procdeck: the CLI is enough for agents. |
| Core handler types only | `defineWorker` (ECS Fargate), `defineMcp`, `defineMailer` (SES), `defineApp` (SSR), static site `.middleware()` (Lambda@Edge) and `seo.googleIndexing` were removed: the owner does not use them, they never ran end to end, and ECS and Lambda@Edge were the most fragile parts. What stays: api, table, queue, cron, bucket, staticSite — the Firebase-like core. |
| Non-literal config options are errors | The TS CLI silently deployed `{}` when a value was computed. Now `NonLiteralError` with the line. |
| Layer hash keeps the TS fingerprint `d6bee05e` | So layers published before the port stay cache hits. |
| One `v*` tag releases everything | Binary, tap, deb/rpm, npm launcher and the runtime package at one version; changesets removed. |
| Single-handler deploy is a filter over the full pipeline | `eff deploy <name>` / `<file>` discover everything (so deps resolve) and deploy the selection; the old file path deployed only tables. |

## What is done

- `internal/discover`, `build`, `aws`, `deploy`, `cli`, `config` — every
  command the TS CLI had (`deploy`, `status`, `logs`, `stats`, `cleanup`,
  `layer`, `config`) plus `discover --json` and `build`.
- Tests: the vitest extraction, layer, entry-point and viewer-request
  suites ported to Go table tests; `go test ./...` green. Runtime package
  unchanged apart from `defineConfig` and the removed handler types.
- `eff deploy --dry-run`, `eff discover`, `eff build --layer`, `eff layer`
  verified on `integration/` (config: `integration/effortless.jsonc`).
  Bundles match the TS CLI's last deploy except esbuild's `__esm` helper
  (esbuild 0.25 → 0.28); the layer hash matches (`c3649a15`).
- Release scaffolding: `.goreleaser.yaml`, `install.sh`, `npm/`,
  `.github/workflows/release.yml`, `build.yml` with a Go job.
- Docs: installation, configuration, cli, faq, architecture, README,
  `llms.txt`; `.claude/CLAUDE.md` and agents updated for the layout.
- The TS CLI package, changesets and the MCP server are deleted.

## What is not done yet

1. **A real `eff deploy` has never run.** The machine's AWS credentials were
   invalid during the port. First thing: valid credentials, then in
   `integration/`: `eff status`, `eff deploy`, compare the manifest with the
   previous one in `~/.effortless-aws/integration-test-dev/`, run
   `pnpm test:integration`. Then try `cleanup --stale --dry-run`, `logs`,
   `stats`, `config list`. Expect SDK-shape mistakes in `internal/aws` — that
   code compiled but has not talked to AWS.
2. **CloudFront paths are the least exercised**: static site with routes,
   private bucket routes with signed cookies, custom domains. The
   integration project has a site with API and bucket routes; queue and
   cron have no fixture.
3. **First release**: tag `v1.0.0` (the early repo has `v0.x` tags, so the
   binary starts at 1.0.0 and so does the runtime package). Needs
   `HOMEBREW_TAP_TOKEN` in the repo secrets and npm trusted publishing set
   up for `@effortless-aws/cli`, `@effortless-aws/cli-*` and
   `effortless-aws`. The launcher's CHANGELOG is not written.
4. **Docs site**: `docs/` still depends on `effortless-aws@^0.38` and its
   examples were not re-read page by page; `docs/internal/roadmap.md` is
   untouched.
5. **Dropped without replacement**: the `eff-mcp` server; the legacy
   tag-based `cli/cleanup.ts` (was unused); `apigateway.ts` (unused); the
   handler types and options listed under "Core handler types only", with
   the runner image package and its workflow. Resources deployed with them
   (e.g. the MCP handler of `integration/` on the dev stage) are no longer
   known to `eff cleanup` and have to be removed by hand.

## Ideas parked for after the port

- **Harness for coding agents**: a skill describing the `define*` API and
  the `eff` loop (write handler → `eff discover` → `eff deploy` →
  `eff logs`), an `eff init` that plants it. No model calls inside the CLI.
- **Python as the second handler language**: a `effortless_aws` SDK with
  `define_api` etc. and a runtime discovery mode that prints the manifest;
  layers via `pip install --target` for arm64; the engine stays as is.
- **Runtime discovery for TypeScript** if static extraction starts to bind
  (computed configs): the SDK can print the same manifest at import time.
