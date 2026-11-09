// Package discover finds the handlers a project exports — `defineApi(...)`,
// `defineTable(...)` and the other define* builder chains — by parsing the
// TypeScript statically. Nothing is executed: the chain's literal arguments
// become the handler's config, `.deps()` / `.config()` callbacks are read for
// their keys, and the methods on the chain say whether a Lambda is needed.
package discover

// HandlerType names a define* family: the key of the registry below.
type HandlerType string

const (
	Table      HandlerType = "table"
	App        HandlerType = "app"
	StaticSite HandlerType = "staticSite"
	Queue      HandlerType = "queue"
	Bucket     HandlerType = "bucket"
	Mailer     HandlerType = "mailer"
	Cron       HandlerType = "cron"
	API        HandlerType = "api"
	Worker     HandlerType = "worker"
	MCP        HandlerType = "mcp"
)

// HandlerDef describes one handler type: how it is declared in user code and
// how the runtime wraps it.
type HandlerDef struct {
	// Brand is the `__brand` the runtime stamps on the built handler.
	Brand string
	// DefineFn is the exported constructor, e.g. "defineApi".
	DefineFn string
	// HandlerProps are the chain methods that attach a handler function; a
	// chain with one of them needs a Lambda.
	HandlerProps []string
	// WrapperFn / WrapperPath name the runtime wrapper the entry point imports;
	// empty for types that have no Lambda of their own (app, mailer).
	WrapperFn   string
	WrapperPath string
}

// Handlers is the registry of every handler type — the single source of
// truth that discovery, build and deploy read.
var Handlers = map[HandlerType]HandlerDef{
	Table: {
		Brand: "effortless-table", DefineFn: "defineTable",
		HandlerProps: []string{"onRecord", "onRecordBatch"},
		WrapperFn:    "wrapTableStream", WrapperPath: "~/runtime/wrap-table-stream",
	},
	App: {
		Brand: "effortless-app", DefineFn: "defineApp",
	},
	StaticSite: {
		Brand: "effortless-static-site", DefineFn: "defineStaticSite",
		HandlerProps: []string{"middleware"},
		WrapperFn:    "wrapMiddleware", WrapperPath: "~/runtime/wrap-middleware",
	},
	Queue: {
		Brand: "effortless-queue", DefineFn: "defineQueue",
		HandlerProps: []string{"onMessage", "onMessageBatch"},
		WrapperFn:    "wrapQueue", WrapperPath: "~/runtime/wrap-queue",
	},
	Bucket: {
		Brand: "effortless-bucket", DefineFn: "defineBucket",
		HandlerProps: []string{"onObjectCreated", "onObjectRemoved"},
		WrapperFn:    "wrapBucket", WrapperPath: "~/runtime/wrap-bucket",
	},
	Mailer: {
		Brand: "effortless-mailer", DefineFn: "defineMailer",
	},
	Cron: {
		Brand: "effortless-cron", DefineFn: "defineCron",
		HandlerProps: []string{"onTick"},
		WrapperFn:    "wrapCron", WrapperPath: "~/runtime/wrap-cron",
	},
	API: {
		Brand: "effortless-api", DefineFn: "defineApi",
		HandlerProps: []string{"routes"},
		WrapperFn:    "wrapApi", WrapperPath: "~/runtime/wrap-api",
	},
	Worker: {
		Brand: "effortless-worker", DefineFn: "defineWorker",
		HandlerProps: []string{"onMessage"},
		WrapperFn:    "wrapWorker", WrapperPath: "~/runtime/wrap-worker",
	},
	MCP: {
		Brand: "effortless-mcp", DefineFn: "defineMcp",
		HandlerProps: []string{"tools", "resources", "prompts"},
		WrapperFn:    "wrapMcp", WrapperPath: "~/runtime/wrap-mcp",
	},
}

// AllTypes lists the handler types in a stable order (the order the
// TypeScript CLI used for its reports).
var AllTypes = []HandlerType{Table, App, StaticSite, Queue, Bucket, Mailer, API, Cron, Worker, MCP}

// defineFnToType maps "defineApi" → API.
var defineFnToType = func() map[string]HandlerType {
	m := make(map[string]HandlerType, len(Handlers))
	for t, def := range Handlers {
		m[def.DefineFn] = t
	}
	return m
}()

// SecretEntry is one `defineSecret()` in a handler's `.config()` callback.
type SecretEntry struct {
	// PropName is the key in the config object the handler reads.
	PropName string `json:"propName"`
	// SSMKey is the parameter name under the project's SSM prefix: the
	// explicit `key`, else the prop name in kebab-case.
	SSMKey string `json:"ssmKey"`
	// Generate, when set, is the spec for a value minted at deploy time:
	// "hex:N", "base64:N" or "uuid".
	Generate string `json:"generate,omitempty"`
}

// APIRouteEntry is a `.route(pattern, handler)` on a static site, before and
// after resolution to an API handler.
type APIRouteEntry struct {
	// Pattern is the CloudFront path pattern, e.g. "/api/*".
	Pattern string `json:"pattern"`
	// HandlerExport is the export name of the routed API handler (an
	// identifier until ResolveStaticSiteRoutes runs).
	HandlerExport string `json:"handlerExport"`
	// Access is only meaningful once the route turns out to point at a bucket.
	Access string `json:"access,omitempty"`
}

// BucketRouteEntry is a static-site route that resolved to a bucket.
type BucketRouteEntry struct {
	Pattern          string `json:"pattern"`
	BucketExportName string `json:"bucketExportName"`
	// Access is "public" or "private".
	Access string `json:"access"`
}

// ExtractedConfig is everything discovery learns about one exported handler.
type ExtractedConfig struct {
	ExportName string `json:"exportName"`
	// Config is the literal part of the define* argument plus the literal
	// options of `.setup()`, `.stream()` and `.poller()` folded in under
	// "lambda", "stream" and "poller". Values are JSON-shaped: string,
	// float64, bool, nil, []any, map[string]any.
	Config map[string]any `json:"config"`
	// HasHandler says a Lambda is needed: a handler method or `.middleware()`
	// is on the chain.
	HasHandler    bool          `json:"hasHandler"`
	DepsKeys      []string      `json:"depsKeys"`
	SecretEntries []SecretEntry `json:"secretEntries"`
	// StaticGlobs are the `.include()` patterns bundled next to the code.
	StaticGlobs []string `json:"staticGlobs"`
	// RoutePatterns are "GET /path" for APIs and the raw patterns for sites.
	RoutePatterns []string `json:"routePatterns"`
	// APIRoutes / BucketRoutes are a static site's routes (empty otherwise).
	APIRoutes    []APIRouteEntry    `json:"apiRoutes"`
	BucketRoutes []BucketRouteEntry `json:"bucketRoutes"`
}

// ExportRef says which handler type an export name belongs to.
type ExportRef struct {
	Type       HandlerType
	ExportName string
}
