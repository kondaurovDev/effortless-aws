package discover

import (
	"path/filepath"
	"testing"
)

func TestDiscoverCrossFileRoutes(t *testing.T) {
	dir := filepath.Join("testdata", "cross-file-route")
	files, err := ExpandPatterns(dir, []string{"*.ts"})
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "files", files, []string{filepath.Join(dir, "api.ts"), filepath.Join(dir, "site.ts")})

	d, err := Discover(files)
	if err != nil {
		t.Fatal(err)
	}
	sites := d.OfType(StaticSite)
	equal(t, "site groups", len(sites), 1)
	site := sites[0].Exports[0]
	equal(t, "apiRoutes", site.APIRoutes, []APIRouteEntry{{Pattern: "/site-api/*", HandlerExport: "siteApi2"}})

	flat := d.Flatten()
	equal(t, "count", len(flat), 2)
	equal(t, "first", flat[0].ExportName, "siteApi2")
	equal(t, "first type", flat[0].Type, API)
}

func TestExpandPatternsSkipsMissing(t *testing.T) {
	files, err := ExpandPatterns("testdata", []string{"nope/**/*.ts"})
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "files", len(files), 0)
}
