package deploy

import (
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/kondaurovDev/effortless-aws/internal/discover"
)

func TestToSeconds(t *testing.T) {
	cases := map[any]int{30.0: 30, "30s": 30, "5m": 300, "2h": 7200, "1d": 86400, "1.5m": 90}
	for in, want := range cases {
		got, err := ToSeconds(in)
		if err != nil || got != want {
			t.Fatalf("%v: got %d, %v; want %d", in, got, err, want)
		}
	}
	if _, err := ToSeconds("soon"); err == nil {
		t.Fatal("invalid duration accepted")
	}
}

func TestConfigAccessors(t *testing.T) {
	cfg := Config{"lambda": map[string]any{"memory": 512.0, "timeout": "1m", "permissions": []any{"s3:GetObject"}}, "domain": map[string]any{"prod": "x.com"}}
	l, err := cfg.Lambda()
	if err != nil {
		t.Fatal(err)
	}
	if l.Memory != 512 || l.Timeout != 60 || !reflect.DeepEqual(l.Permissions, []string{"s3:GetObject"}) {
		t.Fatalf("%+v", l)
	}
	if cfg.Domain("prod") != "x.com" || cfg.Domain("dev") != "" {
		t.Fatal("domain map")
	}
	if (Config{"domain": "y.com"}).Domain("dev") != "y.com" {
		t.Fatal("domain string")
	}
}

func handler(typ discover.HandlerType, name string, cfg *discover.ExtractedConfig) discover.Handler {
	if cfg == nil {
		cfg = &discover.ExtractedConfig{Config: map[string]any{}}
	}
	cfg.ExportName = name
	return discover.Handler{File: "h.ts", Type: typ, ExportName: name, Config: cfg}
}

func discovered(handlers ...discover.Handler) *discover.Discovered {
	d := &discover.Discovered{}
	for _, h := range handlers {
		d.Groups = append(d.Groups, discover.FileHandlers{File: h.File, Type: h.Type, Exports: []*discover.ExtractedConfig{h.Config}})
	}
	return d
}

func TestResolveEnv(t *testing.T) {
	d := discovered(
		handler(discover.Table, "orders", nil),
		handler(discover.Bucket, "Files", nil),
		handler(discover.Mailer, "mail", &discover.ExtractedConfig{Config: map[string]any{"domain": "example.com"}}),
		handler(discover.Queue, "jobs", nil),
		handler(discover.Worker, "crunch", &discover.ExtractedConfig{Config: map[string]any{"idleTimeout": "10m"}}),
	)
	res, err := buildResources(d, "proj", "dev")
	if err != nil {
		t.Fatal(err)
	}
	env := resolveEnv([]string{"orders", "Files", "mail", "jobs", "crunch"}, []discover.SecretEntry{{PropName: "dbUrl", SSMKey: "db-url"}}, res, "proj", "dev")
	want := map[string]string{
		"EFF_DEP_orders": "table:proj-dev-orders", "EFF_DEP_Files": "bucket:proj-dev-files", "EFF_DEP_mail": "mailer:example.com",
		"EFF_DEP_jobs": "queue:proj-dev-jobs", "EFF_DEP_crunch": "worker:proj-dev-crunch:600", "EFF_PARAM_dbUrl": "/proj/dev/db-url",
	}
	if !reflect.DeepEqual(env.Env, want) {
		t.Fatalf("env %v", env.Env)
	}
	for _, p := range []string{"dynamodb:GetItem", "s3:GetObject", "ses:SendEmail", "sqs:SendMessage", "ecs:UpdateService", "ssm:GetParameter"} {
		found := false
		for _, have := range env.Permissions {
			if have == p {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing permission %s in %v", p, env.Permissions)
		}
	}
	if errs := validateDeps(discovered(handler(discover.API, "api", &discover.ExtractedConfig{Config: map[string]any{}, DepsKeys: []string{"nope"}})), res); len(errs) != 1 {
		t.Fatalf("deps errors %v", errs)
	}
}

func TestValidateHandlerNames(t *testing.T) {
	d := discovered(handler(discover.API, "default", nil), handler(discover.Table, "x", nil), handler(discover.Queue, "x", nil))
	errs := validateHandlerNames(d)
	if len(errs) != 2 || !strings.Contains(errs[0], "defineApi") || !strings.Contains(errs[1], `Duplicate handler name "x"`) {
		t.Fatalf("%v", errs)
	}
}

func TestGenerateSecret(t *testing.T) {
	hex, _ := generateSecret("hex:32")
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(hex) {
		t.Fatalf("hex %q", hex)
	}
	b64, _ := generateSecret("base64:16")
	if len(b64) != 22 {
		t.Fatalf("base64 %q", b64)
	}
	id, _ := generateSecret("uuid")
	if len(id) != 36 {
		t.Fatalf("uuid %q", id)
	}
	if _, err := generateSecret("rot13"); err == nil {
		t.Fatal("unknown spec accepted")
	}
}

func TestKeyPairRoundTrip(t *testing.T) {
	private, public, err := generateRSAKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	derived, err := publicPEMFromPrivate(private)
	if err != nil || derived != public {
		t.Fatalf("public key mismatch: %v", err)
	}
}

func TestRegistryCoversEveryType(t *testing.T) {
	for _, typ := range discover.AllTypes {
		specs, ok := Resources[typ]
		if !ok || len(specs) == 0 {
			t.Fatalf("no resources for %s", typ)
		}
		for _, s := range specs {
			if s.Name == nil || s.Delete == nil {
				t.Fatalf("%s: %s lacks name or delete", typ, s.Label)
			}
		}
	}
	c := NameCtx{Project: "p", Stage: "dev", Handler: "h"}
	if sortedSpecs(Resources[discover.Cron])[0].Label != "Lambda" || Resources[discover.Bucket][1].Name(c) != "p-dev-h" {
		t.Fatal("ordering or naming")
	}
}

func TestSEO(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"index.html", "about/index.html", "404.html", "style.css"} {
		path := filepath.Join(dir, f)
		if err := osMkdirWrite(path); err != nil {
			t.Fatal(err)
		}
	}
	sitemap, err := generateSitemap("https://x.com/", dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sitemap, "<loc>https://x.com/</loc>") || !strings.Contains(sitemap, "<loc>https://x.com/about/</loc>") || strings.Contains(sitemap, "404") {
		t.Fatalf("sitemap:\n%s", sitemap)
	}
	if robots := generateRobots("https://x.com", "sitemap.xml"); !strings.Contains(robots, "Sitemap: https://x.com/sitemap.xml") {
		t.Fatalf("robots %q", robots)
	}
}
