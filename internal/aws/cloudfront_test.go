package aws

import (
	"reflect"
	"strings"
	"testing"

	"github.com/dop251/goja"
)

// runViewerRequest executes the generated CloudFront Function against a
// request and returns the resulting uri, or the redirect location.
func runViewerRequest(t *testing.T, cfg ViewerRequestConfig, uri, host string) (string, string) {
	t.Helper()
	vm := goja.New()
	if _, err := vm.RunString(GenerateViewerRequestCode(cfg)); err != nil {
		t.Fatalf("function does not parse: %v\n%s", err, GenerateViewerRequestCode(cfg))
	}
	handler, _ := goja.AssertFunction(vm.Get("handler"))
	event := vm.NewObject()
	request := vm.NewObject()
	_ = request.Set("uri", uri)
	headers := vm.NewObject()
	if host != "" {
		h := vm.NewObject()
		_ = h.Set("value", host)
		_ = headers.Set("host", h)
	}
	_ = request.Set("headers", headers)
	_ = event.Set("request", request)
	result, err := handler(goja.Undefined(), event)
	if err != nil {
		t.Fatal(err)
	}
	obj := result.ToObject(vm)
	if loc := obj.Get("headers"); loc != nil && !goja.IsUndefined(loc) {
		if location := loc.ToObject(vm).Get("location"); location != nil && !goja.IsUndefined(location) {
			return "", location.ToObject(vm).Get("value").String()
		}
	}
	return obj.Get("uri").String(), ""
}

func TestViewerRequestCode(t *testing.T) {
	spa := ViewerRequestConfig{SpaFallback: true}
	for in, want := range map[string]string{"/": "/", "/style.css": "/style.css", "/images/logo.png": "/images/logo.png", "/about": "/index.html", "/dashboard/settings": "/index.html", "/about.html": "/about.html"} {
		if got, _ := runViewerRequest(t, spa, in, ""); got != want {
			t.Fatalf("spa %s: got %s, want %s", in, got, want)
		}
	}
	rewrite := ViewerRequestConfig{RewriteUrls: true}
	for in, want := range map[string]string{"/": "/index.html", "/about/": "/about/index.html", "/about": "/about/index.html", "/style.css": "/style.css"} {
		if got, _ := runViewerRequest(t, rewrite, in, ""); got != want {
			t.Fatalf("rewrite %s: got %s, want %s", in, got, want)
		}
	}
	www := ViewerRequestConfig{RedirectWwwDomain: "www.example.com", SpaFallback: true}
	if _, loc := runViewerRequest(t, www, "/about", "www.example.com"); loc != "https://example.com/about" {
		t.Fatalf("www redirect: %q", loc)
	}
	if got, loc := runViewerRequest(t, www, "/about", "example.com"); loc != "" || got != "/index.html" {
		t.Fatalf("non-www: %q %q", got, loc)
	}
	if got, _ := runViewerRequest(t, ViewerRequestConfig{}, "/anything", ""); got != "/anything" {
		t.Fatalf("no options: %q", got)
	}
	if !strings.Contains(viewerRequestComment(ViewerRequestConfig{RewriteUrls: true, RedirectWwwDomain: "www.x"}), "URL rewrite + www redirect") {
		t.Fatal("comment")
	}
}

func TestExpandRoutePatterns(t *testing.T) {
	got := expandRoutePatterns([]string{"/api/*", "/health"})
	if !reflect.DeepEqual(got, []string{"/api/*", "/api", "/health"}) {
		t.Fatalf("%v", got)
	}
}

func TestResourceTypeFromArn(t *testing.T) {
	cases := map[string]string{
		"arn:aws:lambda:eu-central-1:1:function:p-dev-h": "lambda", "arn:aws:lambda:eu-central-1:1:layer:p-dev-deps:3": "lambda-layer",
		"arn:aws:iam::1:role/p-dev-h-role": "iam-role", "arn:aws:dynamodb:eu-central-1:1:table/p-dev-h": "dynamodb",
		"arn:aws:cloudfront::1:distribution/E1": "cloudfront-distribution", "arn:aws:scheduler:eu-central-1:1:schedule/default/x": "scheduler", "arn:aws:other": "",
	}
	for arn, want := range cases {
		if got := ResourceTypeFromArn(arn); got != want {
			t.Fatalf("%s: %q", arn, got)
		}
	}
	if FunctionNameFromArn("arn:aws:lambda:eu-central-1:1:function:p-dev-h") != "p-dev-h" {
		t.Fatal("function name")
	}
}
