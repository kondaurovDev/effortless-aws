package discover

import (
	"errors"
	"reflect"
	"testing"
)

func one(t *testing.T, text string, typ HandlerType) *ExtractedConfig {
	t.Helper()
	configs := extract(t, text, typ)
	if len(configs) != 1 {
		t.Fatalf("got %d configs, want 1", len(configs))
	}
	return configs[0]
}

func extract(t *testing.T, text string, typ HandlerType) []*ExtractedConfig {
	t.Helper()
	configs, err := ExtractConfigs(text, typ)
	if err != nil {
		t.Fatal(err)
	}
	return configs
}

func equal(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: got %#v, want %#v", what, got, want)
	}
}

func TestAPIExtraction(t *testing.T) {
	t.Run("basePath from default export", func(t *testing.T) {
		c := one(t, `
      import { defineApi } from "effortless-aws";
      export default defineApi({ basePath: "/api" })
        .get({ path: "/users" }, async ({ req }) => ({ status: 200, body: [] }));
    `, API)
		equal(t, "exportName", c.ExportName, "default")
		equal(t, "config", c.Config, map[string]any{"basePath": "/api"})
		equal(t, "routes", c.RoutePatterns, []string{"GET /users"})
		equal(t, "hasHandler", c.HasHandler, true)
	})

	t.Run("routes stay out of the config", func(t *testing.T) {
		c := one(t, `
      import { defineApi } from "effortless-aws";
      export const api = defineApi({ basePath: "/api" })
        .get({ path: "/users" }, async ({ req }) => ({ status: 200, body: [] }))
        .post({ path: "/users" }, async ({ input }) => ({ status: 201, body: input }));
    `, API)
		equal(t, "exportName", c.ExportName, "api")
		equal(t, "config", c.Config, map[string]any{"basePath": "/api"})
		equal(t, "routes", c.RoutePatterns, []string{"GET /users", "POST /users"})
	})

	t.Run("other define* calls do not match", func(t *testing.T) {
		configs := extract(t, `
      import { defineTable } from "effortless-aws";
      export const api = defineTable({ schema: (input) => input }).build();
    `, API)
		equal(t, "count", len(configs), 0)
	})

	t.Run("deps and secrets", func(t *testing.T) {
		c := one(t, `
      import { defineApi } from "effortless-aws";
      const users = {} as any;
      export default defineApi({ basePath: "/api" })
        .deps(() => ({ users }))
        .config(({ defineSecret }) => ({ dbUrl: defineSecret({ key: "database-url" }) }))
        .get({ path: "/users" }, async ({ req }) => ({ status: 200, body: [] }));
    `, API)
		equal(t, "deps", c.DepsKeys, []string{"users"})
		equal(t, "secrets", c.SecretEntries, []SecretEntry{{PropName: "dbUrl", SSMKey: "database-url"}})
	})

	t.Run("aliased import and namespace call", func(t *testing.T) {
		c := one(t, `
      import { defineApi as api } from "effortless-aws";
      export const hello = api({ basePath: "/hello" }).get({ path: "/" }, () => ({}));
    `, API)
		equal(t, "exportName", c.ExportName, "hello")
	})

	t.Run("a non-literal config is an error with its line", func(t *testing.T) {
		_, err := ExtractConfigs(`
      import { defineApi } from "effortless-aws";
      const base = "/x";
      export const hello = defineApi({
        basePath: base,
      }).get({ path: "/" }, () => ({}));
    `, API)
		var nonLiteral *NonLiteralError
		if !errors.As(err, &nonLiteral) {
			t.Fatalf("got %v, want a NonLiteralError", err)
		}
		equal(t, "error", *nonLiteral, NonLiteralError{Export: "hello", Method: "defineApi", Key: "basePath", Line: 5})
	})
}

func TestDepsExtraction(t *testing.T) {
	cases := []struct {
		name string
		deps string
		want []string
	}{
		{"shorthand", `.deps(() => ({ orders }))`, []string{"orders"}},
		{"several", `.deps(() => ({ orders, users }))`, []string{"orders", "users"}},
		{"explicit assignment", `.deps(() => ({ orders: orders }))`, []string{"orders"}},
		{"block body", `.deps(() => { return { orders }; })`, []string{"orders"}},
		{"function expression", `.deps(function () { return { orders, users }; })`, []string{"orders", "users"}},
		{"none", ``, []string{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := one(t, `
        import { defineApi } from "effortless-aws";
        const orders = {} as any; const users = {} as any;
        export const api = defineApi({ basePath: "/orders" })`+c.deps+`
          .post({ path: "/create" }, async ({ req }) => ({ status: 201 }));
      `, API)
			equal(t, "deps", cfg.DepsKeys, c.want)
			equal(t, "config", cfg.Config, map[string]any{"basePath": "/orders"})
		})
	}

	t.Run("table handler", func(t *testing.T) {
		c := one(t, `
      import { defineTable } from "effortless-aws";
      const users = {} as any;
      export const orders = defineTable()
        .deps(() => ({ users }))
        .onRecord(async ({ record, deps }) => {});
    `, Table)
		equal(t, "deps", c.DepsKeys, []string{"users"})
		equal(t, "config", c.Config, map[string]any{})
	})
}

func TestSecretExtraction(t *testing.T) {
	cases := []struct {
		name   string
		config string
		want   []SecretEntry
	}{
		{"explicit key", `dbUrl: defineSecret({ key: "database-url" })`, []SecretEntry{{PropName: "dbUrl", SSMKey: "database-url"}}},
		{"several", `dbUrl: defineSecret({ key: "database-url" }), apiKey: defineSecret({ key: "stripe-api-key" })`,
			[]SecretEntry{{PropName: "dbUrl", SSMKey: "database-url"}, {PropName: "apiKey", SSMKey: "stripe-api-key"}}},
		{"kebab-case from the prop name", `authSecret: defineSecret(), dbUrl: defineSecret()`,
			[]SecretEntry{{PropName: "authSecret", SSMKey: "auth-secret"}, {PropName: "dbUrl", SSMKey: "db-url"}}},
		{"generate hex", `authSecret: defineSecret({ generate: "hex:32" })`, []SecretEntry{{PropName: "authSecret", SSMKey: "auth-secret", Generate: "hex:32"}}},
		{"generate base64", `token: defineSecret({ generate: "base64:16" })`, []SecretEntry{{PropName: "token", SSMKey: "token", Generate: "base64:16"}}},
		{"generate uuid", `instanceId: defineSecret({ generate: "uuid" })`, []SecretEntry{{PropName: "instanceId", SSMKey: "instance-id", Generate: "uuid"}}},
		{"key and generate", `hmacKey: defineSecret({ key: "hmac-secret", generate: "hex:64" })`, []SecretEntry{{PropName: "hmacKey", SSMKey: "hmac-secret", Generate: "hex:64"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := one(t, `
        import { defineApi } from "effortless-aws";
        export const api = defineApi({ basePath: "/orders" })
          .config(({ defineSecret }) => ({ `+c.config+` }))
          .get({ path: "/" }, () => ({}));
      `, API)
			equal(t, "secrets", cfg.SecretEntries, c.want)
			equal(t, "config", cfg.Config, map[string]any{"basePath": "/orders"})
		})
	}

	t.Run("none", func(t *testing.T) {
		c := one(t, `
      import { defineApi } from "effortless-aws";
      export const hello = defineApi({ basePath: "/hello" }).get({ path: "/" }, () => ({}));
    `, API)
		equal(t, "secrets", c.SecretEntries, []SecretEntry{})
	})

	t.Run("table handler", func(t *testing.T) {
		c := one(t, `
      import { defineTable } from "effortless-aws";
      export const orders = defineTable()
        .config(({ defineSecret }) => ({ webhookUrl: defineSecret({ key: "webhook-url" }) }))
        .onRecord(async ({ record, config }) => {});
    `, Table)
		equal(t, "secrets", c.SecretEntries, []SecretEntry{{PropName: "webhookUrl", SSMKey: "webhook-url"}})
		equal(t, "config", c.Config, map[string]any{})
	})
}

func TestStaticGlobs(t *testing.T) {
	t.Run("one include", func(t *testing.T) {
		c := one(t, `
      import { defineApi } from "effortless-aws";
      export const widget = defineApi({ basePath: "/widget" }).include("src/templates/*.ejs").get({ path: "/" }, () => ({}));
    `, API)
		equal(t, "globs", c.StaticGlobs, []string{"src/templates/*.ejs"})
		equal(t, "config", c.Config, map[string]any{"basePath": "/widget"})
	})
	t.Run("chained includes", func(t *testing.T) {
		c := one(t, `
      import { defineApi } from "effortless-aws";
      export default defineApi({ basePath: "/widget" }).include("src/templates/*.ejs").include("src/assets/*.css").get({ path: "/" }, () => ({}));
    `, API)
		equal(t, "exportName", c.ExportName, "default")
		equal(t, "globs", c.StaticGlobs, []string{"src/templates/*.ejs", "src/assets/*.css"})
	})
	t.Run("table include", func(t *testing.T) {
		c := one(t, `
      import { defineTable } from "effortless-aws";
      export const orders = defineTable().include("src/templates/report.ejs").onRecord(async ({ record }) => {});
    `, Table)
		equal(t, "globs", c.StaticGlobs, []string{"src/templates/report.ejs"})
	})
	t.Run("none", func(t *testing.T) {
		c := one(t, `
      import { defineTable } from "effortless-aws";
      export const orders = defineTable().onRecord(async ({ record }) => {});
    `, Table)
		equal(t, "globs", c.StaticGlobs, []string{})
	})
}

func TestTableExtraction(t *testing.T) {
	t.Run("config, stream and setup", func(t *testing.T) {
		c := one(t, `
      import { defineTable } from "effortless-aws";
      export const orders = defineTable({ billingMode: "PAY_PER_REQUEST" })
        .stream({ streamView: "NEW_AND_OLD_IMAGES", batchSize: 50, maxRetries: 5 })
        .setup({ memory: 512 })
        .onRecord(async ({ record }) => { console.log(record); });
    `, Table)
		equal(t, "exportName", c.ExportName, "orders")
		equal(t, "config", c.Config, map[string]any{
			"billingMode": "PAY_PER_REQUEST",
			"stream":      map[string]any{"streamView": "NEW_AND_OLD_IMAGES", "batchSize": 50.0, "maxRetries": 5.0},
			"lambda":      map[string]any{"memory": 512.0},
		})
		equal(t, "hasHandler", c.HasHandler, true)
	})
	t.Run("default export", func(t *testing.T) {
		c := one(t, `
      import { defineTable } from "effortless-aws";
      export default defineTable().onRecord(async ({ record }) => {});
    `, Table)
		equal(t, "exportName", c.ExportName, "default")
		equal(t, "hasHandler", c.HasHandler, true)
	})
	t.Run("resource-only", func(t *testing.T) {
		c := one(t, `
      import { defineTable } from "effortless-aws";
      export const users = defineTable().build();
    `, Table)
		equal(t, "hasHandler", c.HasHandler, false)
	})
	t.Run("several exports", func(t *testing.T) {
		configs := extract(t, `
      import { defineTable } from "effortless-aws";
      export const orders = defineTable().onRecord(async ({ record }) => {});
      export const users = defineTable().onRecord(async ({ record }) => {});
    `, Table)
		names := []string{configs[0].ExportName, configs[1].ExportName}
		equal(t, "names", names, []string{"orders", "users"})
	})
	t.Run("setup with a function and options", func(t *testing.T) {
		c := one(t, `
      import { defineTable } from "effortless-aws";
      export const orders = defineTable()
        .setup(() => ({ db: "pool" }), { memory: 256, timeout: "30 seconds" })
        .onRecord(async ({ record }) => {});
    `, Table)
		equal(t, "config", c.Config, map[string]any{"lambda": map[string]any{"memory": 256.0, "timeout": "30 seconds"}})
	})
}

func TestQueueExtraction(t *testing.T) {
	t.Run("named export", func(t *testing.T) {
		c := one(t, `
      import { defineQueue } from "effortless-aws";
      export const orderQueue = defineQueue({ fifo: true }).poller({ batchSize: 5 }).onMessage(async ({ message }) => {});
    `, Queue)
		equal(t, "exportName", c.ExportName, "orderQueue")
		equal(t, "config", c.Config, map[string]any{"fifo": true, "poller": map[string]any{"batchSize": 5.0}})
		equal(t, "hasHandler", c.HasHandler, true)
	})
	t.Run("runtime props are stripped", func(t *testing.T) {
		c := one(t, `
      import { defineQueue } from "effortless-aws";
      export const q = defineQueue({ fifo: true, maxReceiveCount: 5, schema: (input) => input })
        .poller({ batchSize: 10 })
        .setup(() => ({ db: "pool" }))
        .onMessage(async ({ message }) => {});
    `, Queue)
		equal(t, "config", c.Config, map[string]any{"fifo": true, "maxReceiveCount": 5.0, "poller": map[string]any{"batchSize": 10.0}})
	})
	t.Run("poller calls merge", func(t *testing.T) {
		c := one(t, `
      import { defineQueue } from "effortless-aws";
      export const q = defineQueue({ fifo: true }).poller({ batchSize: 3 }).poller({ batchWindow: "2s" }).onMessage(async ({ message }) => {});
    `, Queue)
		equal(t, "poller", c.Config["poller"], map[string]any{"batchSize": 3.0, "batchWindow": "2s"})
	})
	t.Run("batch handler", func(t *testing.T) {
		c := one(t, `
      import { defineQueue } from "effortless-aws";
      export default defineQueue({ fifo: true }).poller({ batchSize: 3 }).onMessageBatch(async ({ messages }) => {});
    `, Queue)
		equal(t, "hasHandler", c.HasHandler, true)
	})
}

func TestStaticSiteExtraction(t *testing.T) {
	t.Run("named export", func(t *testing.T) {
		c := one(t, `
      import { defineStaticSite } from "effortless-aws";
      export const docs = defineStaticSite({ dir: "dist", errorPage: "index.html", build: "npm run build" }).build();
    `, StaticSite)
		equal(t, "exportName", c.ExportName, "docs")
		equal(t, "config", c.Config, map[string]any{"dir": "dist", "errorPage": "index.html", "build": "npm run build"})
		equal(t, "hasHandler", c.HasHandler, false)
		equal(t, "deps", c.DepsKeys, []string{})
		equal(t, "routes", c.RoutePatterns, []string{})
		equal(t, "apiRoutes", c.APIRoutes, []APIRouteEntry{})
	})
	t.Run("middleware means a handler", func(t *testing.T) {
		c := one(t, `
      import { defineStaticSite } from "effortless-aws";
      export const admin = defineStaticSite({ dir: "admin/dist" })
        .middleware(async (request) => { if (!request.cookies.session) { return { redirect: "/login" }; } })
        .build();
    `, StaticSite)
		equal(t, "hasHandler", c.HasHandler, true)
		equal(t, "config", c.Config, map[string]any{"dir": "admin/dist"})
	})
	t.Run("per-stage domain", func(t *testing.T) {
		c := one(t, `
      import { defineStaticSite } from "effortless-aws";
      export const app = defineStaticSite({ dir: "dist", domain: { prod: "example.com", dev: "dev.example.com" } }).build();
    `, StaticSite)
		equal(t, "domain", c.Config["domain"], map[string]any{"prod": "example.com", "dev": "dev.example.com"})
	})
	t.Run("routes to api handlers", func(t *testing.T) {
		c := one(t, `
      import { defineApi, defineStaticSite } from "effortless-aws";
      export const api = defineApi({ basePath: "/api" });
      export const auth = defineApi({ basePath: "/auth" });
      export const app = defineStaticSite({ dir: "dist" }).route("/api/*", api).route("/auth/*", auth).build();
    `, StaticSite)
		equal(t, "patterns", c.RoutePatterns, []string{"/api/*", "/auth/*"})
		equal(t, "apiRoutes", c.APIRoutes, []APIRouteEntry{{Pattern: "/api/*", HandlerExport: "api"}, {Pattern: "/auth/*", HandlerExport: "auth"}})
	})
	t.Run("defineApp does not match", func(t *testing.T) {
		configs := extract(t, `
      import { defineApp } from "effortless-aws";
      export const app = defineApp()({ path: "/app", dir: "src/webapp" });
    `, StaticSite)
		equal(t, "count", len(configs), 0)
	})

	bucketCases := []struct {
		name, route, access string
	}{
		{"private", `.route("/files/*", storage, { access: "private" })`, "private"},
		{"public", `.route("/files/*", storage, { access: "public" })`, "public"},
		{"default public", `.route("/files/*", storage)`, "public"},
	}
	for _, bc := range bucketCases {
		t.Run("bucket route "+bc.name, func(t *testing.T) {
			text := `
        import { defineStaticSite, defineBucket } from "effortless-aws";
        export const storage = defineBucket({ prefix: "uploads/" }).onUpload(async () => {});
        export const app = defineStaticSite({ dir: "dist" })` + bc.route + `.build();
      `
			configs := extract(t, text, StaticSite)
			equal(t, "count", len(configs), 1)
			wantAccess := bc.access
			if bc.name == "default public" {
				wantAccess = ""
			}
			equal(t, "before", configs[0].APIRoutes, []APIRouteEntry{{Pattern: "/files/*", HandlerExport: "storage", Access: wantAccess}})
			ResolveStaticSiteRoutes(configs, map[string]ExportRef{"storage": {Type: Bucket, ExportName: "storage"}}, text)
			equal(t, "bucketRoutes", configs[0].BucketRoutes, []BucketRouteEntry{{Pattern: "/files/*", BucketExportName: "storage", Access: bc.access}})
			equal(t, "apiRoutes", configs[0].APIRoutes, []APIRouteEntry{})
		})
	}
}

func TestAppExtraction(t *testing.T) {
	t.Run("factory form", func(t *testing.T) {
		c := one(t, `
      import { defineApp } from "effortless-aws";
      export default defineApp()({ server: ".output/server", assets: ".output/public", path: "/", timeout: 30 });
    `, App)
		equal(t, "exportName", c.ExportName, "default")
		equal(t, "config", c.Config, map[string]any{"server": ".output/server", "assets": ".output/public", "path": "/", "timeout": 30.0})
	})
	t.Run("memory, permissions and domain", func(t *testing.T) {
		c := one(t, `
      import { defineApp } from "effortless-aws";
      export const app = defineApp()({
        server: ".output/server", assets: ".output/public", memory: 1024,
        permissions: ["s3:GetObject"], domain: { prod: "app.example.com", staging: "staging.example.com" },
      });
    `, App)
		equal(t, "memory", c.Config["memory"], 1024.0)
		equal(t, "permissions", c.Config["permissions"], []any{"s3:GetObject"})
		equal(t, "domain", c.Config["domain"], map[string]any{"prod": "app.example.com", "staging": "staging.example.com"})
		equal(t, "deps", c.DepsKeys, []string{})
	})
	t.Run("sites and apis do not match", func(t *testing.T) {
		equal(t, "site", len(extract(t, `
      import { defineStaticSite } from "effortless-aws";
      export const docs = defineStaticSite({ dir: "dist", build: "npm run build" }).build();
    `, App)), 0)
		equal(t, "api", len(extract(t, `
      import { defineApi } from "effortless-aws";
      export const api = defineApi({ basePath: "/api" }).get({ path: "/" }, async ({ req }) => ({ status: 200 }));
    `, App)), 0)
	})
}

func TestExtractAll(t *testing.T) {
	all, err := ExtractAll(`
    import { defineApi, defineTable, defineCron } from "effortless-aws";
    export const orders = defineTable().onRecord(async () => {});
    export const api = defineApi({ basePath: "/api" }).get({ path: "/" }, () => ({}));
    export const nightly = defineCron({ schedule: "rate(1 day)" }).onTick(async () => {});
    export const unfinished = defineTable();
    const notExported = defineApi({ basePath: "/x" }).get({ path: "/" }, () => ({}));
  `)
	if err != nil {
		t.Fatal(err)
	}
	var types []HandlerType
	for _, e := range all {
		types = append(types, e.Type)
	}
	equal(t, "types", types, []HandlerType{Table, API, Cron})
	equal(t, "cron config", all[2].Configs[0].Config, map[string]any{"schedule": "rate(1 day)"})
}

func TestLiterals(t *testing.T) {
	c := one(t, `
    import { defineApi } from "effortless-aws";
    export const api = defineApi({
      basePath: "/api", memory: -1, enabled: true, nothing: null, skipped: undefined,
      list: [1, "two", { three: 3 }], tpl: `+"`plain`"+`, hex: 0x10, asserted: 5 as number,
    }).get({ path: "/" }, () => ({}));
  `, API)
	equal(t, "config", c.Config, map[string]any{
		"basePath": "/api", "memory": -1.0, "enabled": true, "nothing": nil,
		"list": []any{1.0, "two", map[string]any{"three": 3.0}}, "tpl": "plain", "hex": 16.0, "asserted": 5.0,
	})
}
