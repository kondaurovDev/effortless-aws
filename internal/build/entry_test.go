package build

import (
	"strings"
	"testing"

	"github.com/kondaurovDev/effortless-aws/internal/discover"
)

func TestGenerateEntryPoint(t *testing.T) {
	named := GenerateEntryPoint("./handler.ts", "myApi", discover.API, "")
	for _, want := range []string{
		`import { myApi } from "./handler.ts";`,
		`import { wrapApi } from "~/runtime/wrap-api";`,
		"export const handler = wrapApi(myApi);",
		"await handler.__preload?.();",
	} {
		if !strings.Contains(named, want) {
			t.Fatalf("named entry lacks %q:\n%s", want, named)
		}
	}
	if strings.Index(named, "export const handler") > strings.Index(named, "__preload") {
		t.Fatal("preload must come after the handler export")
	}

	def := GenerateEntryPoint("./handler.ts", "default", discover.API, "")
	if !strings.Contains(def, `import __handler from "./handler.ts";`) || !strings.Contains(def, "wrapApi(__handler)") {
		t.Fatalf("default entry:\n%s", def)
	}

	custom := GenerateEntryPoint("./handler.ts", "myApi", discover.API, "/custom/runtime")
	if !strings.Contains(custom, `from "/custom/runtime/wrap-api"`) {
		t.Fatalf("custom runtime dir:\n%s", custom)
	}

	wrappers := map[discover.HandlerType]string{
		discover.API: "wrapApi", discover.Cron: "wrapCron", discover.Bucket: "wrapBucket",
		discover.Queue: "wrapQueue", discover.Table: "wrapTableStream", discover.MCP: "wrapMcp",
	}
	for typ, fn := range wrappers {
		if got := GenerateEntryPoint("./h.ts", "handler", typ, ""); !strings.Contains(got, "export const handler = "+fn+"(handler);") {
			t.Fatalf("%s: %s", typ, got)
		}
	}
}

func TestGenerateMiddlewareEntryPoint(t *testing.T) {
	entry, exportName, err := GenerateMiddlewareEntryPoint(`
    import { defineStaticSite } from "effortless-aws";
    import { Auth } from "../core";
    export const webapp = defineStaticSite({ dir: "dist" })
      .middleware((request) => {
        if (request.cookies[Auth.COOKIE] === Auth.TOKEN) return;
        return { redirect: "/login" };
      })
      .build();
  `, "/fake/runtime")
	if err != nil {
		t.Fatal(err)
	}
	if exportName != "webapp" {
		t.Fatalf("export %q", exportName)
	}
	for _, want := range []string{`import { Auth } from "../core";`, `from "/fake/runtime/wrap-middleware"`, "wrapMiddlewareFn(__middleware)", "Auth.COOKIE"} {
		if !strings.Contains(entry, want) {
			t.Fatalf("entry lacks %q:\n%s", want, entry)
		}
	}
	for _, unwanted := range []string{"defineStaticSite", `dir: "dist"`} {
		if strings.Contains(entry, unwanted) {
			t.Fatalf("entry carries %q:\n%s", unwanted, entry)
		}
	}

	if _, _, err := GenerateMiddlewareEntryPoint(`export const x = 1;`, ""); err == nil {
		t.Fatal("no middleware should be an error")
	}
}
