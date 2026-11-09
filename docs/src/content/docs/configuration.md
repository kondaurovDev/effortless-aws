---
title: Configuration
description: Project and per-handler configuration options.
---

Every Effortless project starts with a config file in the project root. This is where you set the project name, AWS region, and tell Effortless where to find your handlers.

## Overview

Create `effortless.jsonc` (or `effortless.json`) at the root of your project:

```jsonc
// effortless.jsonc
{
  "$schema": "https://unpkg.com/@effortless-aws/cli/schema.json",
  "name": "my-service",
  "region": "eu-central-1",
  "handlers": ["src/**/*.ts"]
}
```

That's the minimum — a name, a region, and a pattern to find handlers. The `$schema` line gives your editor completion and validation; comments and trailing commas are fine. Effortless will discover all `defineApi`, `defineTable`, `defineQueue`, and other handler exports in matching files.

An unknown key is an error, so a typo never quietly does nothing.

## Project Config

### `name` (required)

The project name is used as a prefix for all AWS resources: Lambda functions, DynamoDB tables, SQS queues, IAM roles, etc.

For example, with `"name": "orders"` and stage `dev`, a handler named `createOrder` becomes `orders-dev-createOrder` in AWS.

Choose a short, unique name — changing it later means redeploying everything.

### `region`

AWS region where all resources will be created. Default: `"eu-central-1"`.

Can be overridden per deploy with `eff deploy --region us-east-1`.

### `stage`

Deployment stage for resource isolation. Each stage gets its own set of resources — different Lambda functions, different DynamoDB tables, different queues. Default: `"dev"`.

Override per deploy with `eff deploy --stage prod`. This lets you run multiple environments in the same AWS account without conflicts.

### `handlers`

Glob patterns or directory paths to scan for handler exports. Used by `eff deploy` (without a target) to discover all handlers.

```jsonc
"handlers": "src"
```

```jsonc
"handlers": ["src/**/*.ts", "lib/**/*.handler.ts"]
```

A directory is scanned for `**/*.ts`; a `.ts` file and a glob are used as written.

If you pass a file to the CLI (`eff deploy src/api.ts`), only that file's handlers are deployed — discovery still covers everything, so deps resolve.

### Architecture

All Lambdas run on **ARM64** (AWS Graviton2). Graviton2 is ~20% cheaper than x86_64 and offers better price-performance for most Node.js workloads. This is not configurable — there's no reason to use x86 for new Lambda functions.

## Per-handler Overrides

Every Lambda-backed handler accepts per-Lambda overrides (`memory`, `timeout`, `permissions`, `logLevel`) via `.setup({...})`. Pass an options object to `.setup()` directly for settings-only, or add it as a second argument after a setup factory function.

```typescript
import { defineApi } from "effortless-aws";

export const processImage = defineApi({ basePath: "/images" })
  .setup({
    memory: 1024,                              // needs more memory for image processing
    timeout: "2m",                             // 2 minutes
    permissions: ["s3:GetObject", "s3:PutObject"],
  })
  .post({ path: "/resize" }, async ({ req }) => {
    // ...
  });
```

If you also need cold-start init, pass both a factory and settings:

```typescript
.setup(
  async ({ deps }) => ({ bucket: deps.images }),
  { memory: 1024, timeout: "2m" },
)
```

Defaults: 256 MB and 30 seconds. Options are read from your code without running it, so they have to be written inline — a value computed elsewhere (`memory: SIZE`) is reported with its line instead of being deployed as something else.

### `memory` and `timeout`

Override the defaults for a specific handler. Timeout accepts a `Duration` — a plain number of seconds or a string like `"30s"`, `"2m"`, `"1h"`.

:::tip
For CPU-intensive handlers (image processing, PDF generation), increase `memory` — AWS allocates proportional CPU. 1769 MB gives you one full vCPU.
:::

### `permissions`

Additional IAM permissions for the Lambda's execution role. Use the `service:action` shorthand:

```typescript
.setup({
  permissions: ["s3:GetObject", "s3:PutObject", "ses:SendEmail"],
})
```

These are added on top of any permissions Effortless manages automatically (e.g., DynamoDB access for `deps`, SSM access for `config`).

:::note
Effortless auto-manages permissions for built-in features. You only need `permissions` for AWS services you call directly in your handler code.
:::

### `logLevel`

Controls the verbosity of structured logs emitted to CloudWatch. Defaults to `"info"` for `defineApi`, `defineTable`, and `defineQueue`.

| Level | What gets logged |
|-------|-----------------|
| `"error"` | Only errors (`console.error`) |
| `"info"` | Errors + execution summary (handler, type, duration) |
| `"debug"` | Info + input/output args (truncated) |

```typescript
.setup({ logLevel: "debug" })   // log everything including input/output
```

Developer `console.*` calls are also filtered by this level — `console.debug()` is suppressed at `"info"`, and `console.log()`/`console.info()` are suppressed at `"error"`. `console.error` and `console.warn` always pass through.
