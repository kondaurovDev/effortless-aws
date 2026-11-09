---
title: Installation
description: Install effortless-aws, set up credentials, and deploy your first handler.
---

## Install

Two pieces: the `effortless-aws` package your handlers import, and the `eff` command that deploys them. `eff` is a single native binary, with no Node needed to run it.

```bash
# Runtime library — add to your project
npm install effortless-aws

# The eff command, one of:
brew install kondaurovDev/tap/effortless-aws                                        # macOS, with shell completions
curl -fsSL https://raw.githubusercontent.com/kondaurovDev/effortless-aws/main/install.sh | sh   # macOS / Linux
npm install -D @effortless-aws/cli                                                  # pins the version per project; run as `pnpm eff` / `npx eff`
```

Every GitHub release also carries a tarball, `.deb` and `.rpm` per platform, and `go install github.com/kondaurovDev/effortless-aws@latest` builds it from source.

## AWS Credentials

Effortless deploys directly to your AWS account using the AWS SDK. You need working credentials before running `eff deploy`.

Any standard AWS credential method works:

- **`~/.aws/credentials`** — static access keys (simplest for local dev)
- **Environment variables** — `AWS_ACCESS_KEY_ID` + `AWS_SECRET_ACCESS_KEY`
- **SSO** — `aws sso login` if your org uses IAM Identity Center
- **IAM role** — for CI/CD environments (GitHub Actions, etc.)

Verify with:

```bash
aws sts get-caller-identity
```

:::caution
The IAM user or role needs permissions to manage Lambda, DynamoDB, IAM roles, S3, SQS, CloudFront, and SSM. `AdministratorAccess` is simplest for development — scope it down for production.
:::

:::note[Coming soon]
A [Control Plane Lambda](/roadmap#control-plane--web-dashboard) is planned that will handle deploys inside your AWS account — no local credentials needed. One-time setup, then developers only need an API key.
:::

## First deploy

### 1. Create the config file

```jsonc
// effortless.jsonc
{
  "$schema": "https://unpkg.com/@effortless-aws/cli/schema.json",
  "name": "my-service",
  "region": "eu-central-1",
  "handlers": ["src/**/*.ts"]
}
```

### 2. Define a handler

```typescript
// src/api.ts
import { defineApi } from "effortless-aws";

export const hello = defineApi({ basePath: "/hello" })
  .get({ path: "/" }, async () => ({
    status: 200,
    body: { message: "Hello from Effortless!" },
  }));
```

### 3. Deploy

```bash
eff deploy
```

That's it. Lambda + Function URL + IAM role created in ~10 seconds.

## Next steps

- [Definitions](/definitions/) — all definition types and their options
- [Configuration](/configuration/) — project and per-handler config
- [CLI](/cli/) — available commands
