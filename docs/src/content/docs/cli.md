---
title: CLI Commands
description: Available CLI commands for deploying, managing, and debugging.
---

`eff` is a single native binary — see [Installation](/installation/) for the ways to get it. It is also available as `effortless`.

### Quick start

```bash
# Deploy everything defined in your project
eff deploy

# Check what's deployed
eff status

# Remove a specific handler's resources
eff cleanup --handler createUser
```

### Typical workflow

1. Write handlers using `defineApi`, `defineTable`, etc.
2. If handlers use `defineSecret()` — run `eff config` to set missing values
3. Run `eff deploy` — creates all AWS resources automatically (warns about missing parameters)
4. Remove or rename a handler → run `eff deploy` again, then `eff cleanup --stale` to delete what the code no longer has

:::tip
All commands read project name, stage, and region from `effortless.jsonc` — you rarely need to pass `--project` or `--region` manually. A flag beats the config, the config beats the default.
:::

**Options shared by every AWS-facing command:**

| Flag | Alias | Description | Default |
|------|-------|-------------|---------|
| `--project <name>` | `-p` | Project name | `name` in config |
| `--stage <name>` | `-s` | Deployment stage | `stage` in config, else `dev` |
| `--region <name>` | `-r` | AWS region | `region` in config, else `eu-central-1` |
| `--verbose` | `-v` | Debug logging | |

## deploy

Deploy handlers to AWS. See [Architecture → Deploy Algorithm](/architecture/#deploy-algorithm) for the full flow.

```bash
eff deploy [target] [options]
```

Without `target`, deploys all handlers matching `handlers` in `effortless.jsonc`. With `target`, deploys one handler by name or the handlers of one file. Discovery still covers the whole project, so deps resolve either way.

```bash
eff deploy                 # everything
eff deploy ./src/api.ts    # the handlers in one file
eff deploy createUser      # one handler
eff deploy --dry-run       # discover, validate and bundle, touch nothing
```

**Options:** the shared ones, plus

| Flag | Description |
|------|-------------|
| `--dry-run` | Discover, validate and bundle without deploying |
| `--no-sites` | Skip static sites |

**What happens during deploy:**

- Creates or updates Lambda functions, IAM roles, and related resources for each handler
- Creates or updates Lambda Function URLs for API and MCP handlers
- Creates or updates DynamoDB tables, SQS queues, S3 buckets, schedules, SES identities
- Uploads static sites and SSR apps to S3 + CloudFront
- Creates a shared dependency layer from `dependencies` in `package.json`, reused while they do not change
- Warns about missing SSM parameters declared via `defineSecret()` (see [`config`](#config))

:::note
A handler removed from the code keeps its resources in AWS. `eff status` shows them as stale; `eff cleanup --stale` deletes them.
:::

## status

Compare handlers in your code with what's deployed in AWS. See [Architecture → Resource Discovery](/architecture/#tag-based-discovery-no-state-files) for how resources are found.

```bash
eff status [options]
```

Discovers handlers from your code and queries AWS resources by tags, then shows the diff:

- **new** — handler exists in code but hasn't been deployed yet
- **deployed** — handler is in both code and AWS (shows last deploy time, memory, timeout, messages waiting in its dead-letter queue)
- **stale** — handler exists in AWS but was removed from code

```
Status for my-app/dev:

  new        [api]    createUser
  deployed   [api]    listExpenses  3m ago  256MB  30s
  deployed   [table]  expenses      1h ago  256MB  30s
  stale      [lambda] oldHandler

Total: 1 new, 2 deployed, 1 stale
```

## logs

Show CloudWatch logs for a handler.

```bash
eff logs <handler> [options]
```

Shows recent logs from the handler's Lambda function (or a worker's container). Use `--tail` to keep polling for new ones.

```bash
eff logs processOrder              # last 5 minutes
eff logs processOrder --tail       # follow
eff logs processOrder --since 1h
```

Lambda metadata (request IDs, START/END/REPORT lines) is stripped for readability.

| Flag | Alias | Description | Default |
|------|-------|-------------|---------|
| `--tail` | `-f` | Keep polling for new logs | |
| `--since <duration>` | | How far back to start (`30s`, `5m`, `1h`, `7d`) | `5m` |

## stats

Show a Lambda handler's performance over a window: invocations, errors, throttles, duration percentiles, cold starts, memory use, concurrency and an estimated cost.

```bash
eff stats processOrder               # last 24 hours
eff stats processOrder --since 7d
```

| Flag | Description | Default |
|------|-------------|---------|
| `--since <duration>` | How far back to query (`1h`, `24h`, `7d`) | `24h` |

## cleanup

Delete deployed resources. See [Architecture → Resource Discovery](/architecture/#tag-based-discovery-no-state-files) for how resources are found by tags.

```bash
eff cleanup --handler createUser    # one handler's resources
eff cleanup --stale                 # handlers not in code, leftovers, unused layer versions
eff cleanup --all                   # everything in the stage
eff cleanup --stale --dry-run       # show the plan only
```

The plan is printed first and confirmed before anything is deleted; `--yes` skips the confirmation. Cleanup is name-based — every resource a handler type creates is listed in a registry and derived from `{project}-{stage}-{handler}` — so it does not depend on the tagging API being complete.

| Flag | Alias | Description |
|------|-------|-------------|
| `--handler <name>` | `-H` | Delete only this handler's resources |
| `--stale` | | Delete stale resources: handlers no longer in code, leftovers whose main resource is gone, layer versions no function uses |
| `--all` | | Delete every resource of the stage, shared ones included |
| `--dry-run` | | Show what would be deleted without deleting |
| `--yes` | `-y` | Skip the confirmation |

## config

Manage the secrets handlers declare with `defineSecret()`. See [Architecture → Three-Phase Pattern](/architecture/#three-phase-pattern) for how they flow from code to runtime.

Handlers declare secrets via `.config(({ defineSecret }) => ({ stripeKey: defineSecret({ key: "stripe/secret-key" }) }))`. The CLI discovers all declared secrets from your code and helps you create, list, and update them in SSM Parameter Store, as `SecureString` under `/<project>/<stage>/`.

```bash
eff config                          # prompt for each missing secret
eff config list                     # which are set, which are missing
eff config set stripe/secret-key    # set one
```

```
Missing parameters (my-service / dev)

/my-service/dev/stripe/secret-key (checkout): ********
  ✓ created

  Created 1 parameter(s) (SecureString)
```

Empty input skips a parameter. Input is hidden on a terminal.

:::tip
`eff deploy` warns about missing parameters before deploying, and mints the ones declared with `generate` ("hex:32", "base64:16", "uuid") itself.
:::

## layer

Show or build the dependency layer. See [Architecture → Lambda Layer](/architecture/#lambda-layer-production-dependencies) for how layers are built internally.

Effortless automatically creates a shared Lambda layer from your `dependencies` in `package.json`. It is only republished when they change.

```bash
eff layer             # production deps, layer packages, hash
eff layer --build     # assemble <output>/nodejs/node_modules locally
```

| Flag | Alias | Description | Default |
|------|-------|-------------|---------|
| `--build` | | Assemble the layer directory locally | |
| `--output <dir>` | `-o` | Output directory (with `--build`) | `.effortless` |
| `--verbose` | `-v` | Show all packages | |

:::note
The CLI warns if dev tools (`typescript`, `@types/*`, `eslint`, etc.) are in `dependencies` — they bloat the layer. It also warns if `dependencies` is empty while `devDependencies` is not.
:::

## discover

List the handlers as the deploy sees them — type, config, deps, secrets, routes — without touching AWS. `--json` prints the full manifest, the same data the deploy works from; handy for scripts and coding agents.

```bash
eff discover
eff discover --json
eff discover src/api.ts
```

## build

Bundle the handlers locally the way deploy does, into `.effortless/<name>.mjs` and `.zip`, with the layer's packages kept external. `--layer` packs the layer too.

```bash
eff build
eff build --layer -o out
```
