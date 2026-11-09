# How the `eff` binary is built

The CLI is a Go program at the repo root; the TypeScript side (the
`effortless-aws` runtime package handlers import, the docs, the integration
suite) stays a pnpm workspace. This note is for whoever changes the engine.

## Packages

| Package | Job |
|---|---|
| `internal/cli` | cobra commands. Flags beat the config, the config beats the defaults (`project.go`). |
| `internal/config` | `effortless.jsonc` / `.json` (JSONC via hujson, unknown keys are errors); `schema.json` at the root is its editor schema. |
| `internal/discover` | Finds the exported `define*` chains in the handler files and reads them into `ExtractedConfig`. |
| `internal/build` | Generated entry point → esbuild (as a library) → zip with static files; the dependency layer. |
| `internal/deploy` | One function per handler type, the orchestration, the resource registry, secrets, state. |
| `internal/aws` | Thin wrappers over aws-sdk-go-v2: `Ensure*` (create or reconcile, report what happened) and `Delete*` (missing is fine). CloudFront, ACM and Lambda@Edge use the us-east-1 clients. |

## Discovery is static

Nothing in the project is executed. The parser is Microsoft's typescript-go
(TypeScript 7), reached through the `buke/typescript-go-internal` mirror
because upstream keeps it under `internal/`; it is the same AST tsc has. A
chain is read from its outermost call to the `defineX(...)` root; the root's
object literal becomes the config, `.setup()`/`.stream()`/`.poller()` fold
into it, `.deps()` and `.config()` callbacks are read for their keys, and the
chain's methods say whether a Lambda is needed. A config value that is not a
literal is an error with its line (`NonLiteralError`), not a silent `{}`.

**The language boundary is the manifest.** The deploy consumes only what
`eff discover --json` prints. A second handler language (Python is the
intended one) produces the same manifest its own way — the SDK importing the
modules at discovery time — and the engine does not change.

## Build

The entry point imports the user's export and the runtime wrapper from the
project's `node_modules/effortless-aws/dist/runtime`, then calls the
wrapper's preload. esbuild bundles it for Node 24 ESM with a `createRequire`
banner; `@aws-sdk/*` and `@smithy/*` stay external through an `onResolve`
plugin (so dynamic imports stay lazy), node builtins stay external, and the
layer's packages stay external. Workers bundle the AWS SDK in: they run in a
plain container.

The layer carries the production dependencies with their transitive
dependencies, located through `node_modules`, pnpm's `.pnpm` store and a
second completeness pass. Its hash is `sha256("packing:<fingerprint>\n" +
sorted pkg@version)[:8]`; a version with that hash in its description is
reused. The fingerprint `d6bee05e` is the TypeScript CLI's value for the same
ignore rules, so layers published before the port stay cache hits — change it
when `layerIgnore` changes. Zips are deterministic (fixed timestamps).

## Deploy

1. Discover and validate: no default exports, no duplicate names, every dep
   names a discovered table/bucket/mailer/queue/worker.
2. Secrets: the handlers' `defineSecret()`s as SSM paths; the ones with
   `generate` are minted, the rest listed. Sites with private bucket routes
   get a CloudFront signing key pair (SSM + public key + key group).
3. The layer.
4. Handlers in parallel (5 at a time). Sites and apps that route to APIs or
   buckets run in a second phase, since they need the Function URLs.
5. Orphaned CloudFront Functions are deleted; warnings print; the manifest,
   log and bundles go to `~/.effortless-aws/<project>-<stage>/`.

Resource names are deterministic — `{project}-{stage}-{handler}` with a
suffix per resource — and every resource is tagged `effortless:project/stage/
handler`. Cleanup is name-based from the registry (`registry.go`), with the
tagging API only for the two resources whose names cannot be derived
(distributions, SES identities). A handler that drops its function
(`.build()`) gets its Lambda-only resources removed on the next deploy.

## Release

A `v*` tag runs `.github/workflows/release.yml`: goreleaser builds
darwin/linux × amd64/arm64 (pure Go, `CGO_ENABLED=0`), publishes the GitHub
release with deb/rpm and rewrites the Homebrew cask; `npm/build.mjs`
assembles the platform packages and the launcher `@effortless-aws/cli` (a
Node script that execs the right binary, with `EFF_BINARY` to try a local
build); the runtime package is published at the same version.
