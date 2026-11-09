package discover

import (
	"errors"
	"strings"
	"testing"
)

func TestExtractMiddleware(t *testing.T) {
	t.Run("named export with its imports", func(t *testing.T) {
		mw, err := ExtractMiddleware(`
      import { defineStaticSite } from "effortless-aws";
      import { Auth } from "../core";
      export const webapp = defineStaticSite({ dir: "dist" })
        .middleware((request) => {
          if (request.cookies[Auth.COOKIE] === Auth.TOKEN) return;
          return { redirect: "/login" };
        })
        .build();
    `)
		if err != nil {
			t.Fatal(err)
		}
		equal(t, "export", mw.ExportName, "webapp")
		equal(t, "imports", mw.Imports, []string{`import { Auth } from "../core";`})
		if !strings.Contains(mw.FnText, "Auth.COOKIE") || strings.Contains(mw.FnText, "defineStaticSite") {
			t.Fatalf("fn text %q", mw.FnText)
		}
	})

	t.Run("default export", func(t *testing.T) {
		mw, err := ExtractMiddleware(`
      import { defineStaticSite } from "effortless-aws";
      export default defineStaticSite({ dir: "dist" })
        .middleware((req) => { if (req.uri === "/health") return; return { redirect: "/login" }; })
        .build();
    `)
		if err != nil {
			t.Fatal(err)
		}
		equal(t, "export", mw.ExportName, "default")
		equal(t, "imports", len(mw.Imports), 0)
	})

	t.Run("only referenced imports", func(t *testing.T) {
		mw, err := ExtractMiddleware(`
      import { defineStaticSite } from "effortless-aws";
      import { Auth } from "../core/auth";
      import { Config } from "../config";
      import { HttpClient } from "../core/services";
      export const site = defineStaticSite({ dir: "dist" })
        .middleware((req) => { if (req.cookies[Auth.NAME] === Config.TOKEN) return; return { redirect: "/login" }; })
        .build();
    `)
		if err != nil {
			t.Fatal(err)
		}
		equal(t, "imports", mw.Imports, []string{`import { Auth } from "../core/auth";`, `import { Config } from "../config";`})
	})

	t.Run("none", func(t *testing.T) {
		_, err := ExtractMiddleware(`
      import { defineStaticSite } from "effortless-aws";
      export const site = defineStaticSite({ dir: "dist" }).build();
    `)
		if !errors.Is(err, ErrNoMiddleware) {
			t.Fatalf("got %v", err)
		}
	})
}
