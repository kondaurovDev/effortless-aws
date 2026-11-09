package aws

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/cloudfront"
	"github.com/aws/aws-sdk-go-v2/service/cloudfront/types"
)

const (
	// AWS managed cache policies.
	cachingOptimizedPolicyID = "658327ea-f89d-4fab-a63d-7e88639e58f6"
	cachingDisabledPolicyID  = "4135ea2d-6df8-44a3-9df3-4b5a84be39ad"
	// AWS managed AllViewerExceptHostHeader origin request policy.
	allViewerExceptHostPolicyID = "b689b0a8-53d0-40ab-baf2-68738e2966ac"
	// AWS managed SecurityHeadersPolicy.
	securityHeadersPolicyID = "67f7725c-6f97-4210-82d7-5512b31e9d03"
	// Our cache policy for API routes: no caching unless the origin says so.
	apiCachePolicyName = "Effortless-UseOriginCacheHeaders"
)

func cfTags(tags Tags) *types.Tags {
	items := make([]types.Tag, 0, len(tags))
	for _, k := range tags.keys() {
		items = append(items, types.Tag{Key: str(k), Value: str(tags[k])})
	}
	return &types.Tags{Items: items}
}

// expandRoutePatterns makes `/prefix/*` also cover the bare `/prefix`,
// which CloudFront's pattern does not.
func expandRoutePatterns(patterns []string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, p := range patterns {
		add(p)
		if strings.HasSuffix(p, "/*") {
			add(strings.TrimSuffix(p, "/*"))
		}
	}
	return out
}

// EnsureOAC is an Origin Access Control by name; originType is "s3" or
// "lambda".
func (c *Clients) EnsureOAC(ctx context.Context, name, originType string) (string, error) {
	if originType == "" {
		originType = "s3"
	}
	list, err := c.CloudFront.ListOriginAccessControls(ctx, &cloudfront.ListOriginAccessControlsInput{})
	if err != nil {
		return "", err
	}
	if list.OriginAccessControlList != nil {
		for _, oac := range list.OriginAccessControlList.Items {
			if deref(oac.Name) == name {
				debugf("OAC %s already exists: %s", name, deref(oac.Id))
				return deref(oac.Id), nil
			}
		}
	}
	debugf("Creating Origin Access Control: %s", name)
	out, err := c.CloudFront.CreateOriginAccessControl(ctx, &cloudfront.CreateOriginAccessControlInput{
		OriginAccessControlConfig: &types.OriginAccessControlConfig{
			Name: str(name), Description: str("OAC for effortless-aws: " + name),
			SigningProtocol: types.OriginAccessControlSigningProtocolsSigv4, SigningBehavior: types.OriginAccessControlSigningBehaviorsAlways,
			OriginAccessControlOriginType: types.OriginAccessControlOriginTypes(originType),
		},
	})
	if err != nil {
		return "", err
	}
	return deref(out.OriginAccessControl.Id), nil
}

// EnsurePublicKey is a CloudFront public key (for signed cookies) by name.
func (c *Clients) EnsurePublicKey(ctx context.Context, name, publicKeyPem string) (string, error) {
	list, err := c.CloudFront.ListPublicKeys(ctx, &cloudfront.ListPublicKeysInput{})
	if err != nil {
		return "", err
	}
	if list.PublicKeyList != nil {
		for _, pk := range list.PublicKeyList.Items {
			if deref(pk.Name) == name {
				return deref(pk.Id), nil
			}
		}
	}
	debugf("Creating CloudFront public key: %s", name)
	out, err := c.CloudFront.CreatePublicKey(ctx, &cloudfront.CreatePublicKeyInput{PublicKeyConfig: &types.PublicKeyConfig{
		CallerReference: str(fmt.Sprintf("%s-%d", name, time.Now().UnixMilli())), Name: str(name), EncodedKey: str(publicKeyPem),
		Comment: str("Signing key for effortless-aws: " + name),
	}})
	if err != nil {
		return "", err
	}
	return deref(out.PublicKey.Id), nil
}

// EnsureKeyGroup is a key group holding exactly the public keys.
func (c *Clients) EnsureKeyGroup(ctx context.Context, name string, publicKeyIDs []string) (string, error) {
	list, err := c.CloudFront.ListKeyGroups(ctx, &cloudfront.ListKeyGroupsInput{})
	if err != nil {
		return "", err
	}
	comment := str("Signing key group for effortless-aws: " + name)
	if list.KeyGroupList != nil {
		for _, kg := range list.KeyGroupList.Items {
			if kg.KeyGroup == nil || kg.KeyGroup.KeyGroupConfig == nil || deref(kg.KeyGroup.KeyGroupConfig.Name) != name {
				continue
			}
			id := deref(kg.KeyGroup.Id)
			if !sameSet(kg.KeyGroup.KeyGroupConfig.Items, publicKeyIDs) {
				debugf("Updating Key Group %s with new public keys...", name)
				current, err := c.CloudFront.GetKeyGroupConfig(ctx, &cloudfront.GetKeyGroupConfigInput{Id: str(id)})
				if err != nil {
					return "", err
				}
				if _, err := c.CloudFront.UpdateKeyGroup(ctx, &cloudfront.UpdateKeyGroupInput{
					Id: str(id), IfMatch: current.ETag, KeyGroupConfig: &types.KeyGroupConfig{Name: str(name), Items: publicKeyIDs, Comment: comment},
				}); err != nil {
					return "", err
				}
			}
			return id, nil
		}
	}
	debugf("Creating CloudFront Key Group: %s", name)
	out, err := c.CloudFront.CreateKeyGroup(ctx, &cloudfront.CreateKeyGroupInput{KeyGroupConfig: &types.KeyGroupConfig{Name: str(name), Items: publicKeyIDs, Comment: comment}})
	if err != nil {
		return "", err
	}
	return deref(out.KeyGroup.Id), nil
}

// ============ CloudFront Functions ============

// ViewerRequestConfig says what the viewer-request function does.
type ViewerRequestConfig struct {
	// RewriteUrls appends index.html to directory paths (non-SPA sites).
	RewriteUrls bool
	// SpaFallback sends every extensionless path to /index.html.
	SpaFallback bool
	// RedirectWwwDomain, when set, 301s that host to the bare domain.
	RedirectWwwDomain string
}

// GenerateViewerRequestCode writes the CloudFront Function.
func GenerateViewerRequestCode(cfg ViewerRequestConfig) string {
	var b strings.Builder
	b.WriteString("function handler(event) {\n  var request = event.request;\n")
	if cfg.RedirectWwwDomain != "" {
		primary := strings.TrimPrefix(cfg.RedirectWwwDomain, "www.")
		b.WriteString("  var host = request.headers.host && request.headers.host.value;\n")
		fmt.Fprintf(&b, "  if (host === '%s') {\n", cfg.RedirectWwwDomain)
		b.WriteString("    return {\n      statusCode: 301,\n      statusDescription: 'Moved Permanently',\n")
		fmt.Fprintf(&b, "      headers: { location: { value: 'https://%s' + request.uri } }\n", primary)
		b.WriteString("    };\n  }\n")
	}
	if cfg.SpaFallback {
		b.WriteString("  var uri = request.uri;\n  if (uri === '/' || uri.includes('.')) {\n    return request;\n  }\n  request.uri = '/index.html';\n")
	} else if cfg.RewriteUrls {
		b.WriteString("  var uri = request.uri;\n  if (uri.endsWith('/')) {\n    request.uri += 'index.html';\n  } else if (!uri.includes('.')) {\n    request.uri += '/index.html';\n  }\n")
	}
	b.WriteString("  return request;\n}")
	return b.String()
}

func viewerRequestComment(cfg ViewerRequestConfig) string {
	var parts []string
	if cfg.RewriteUrls {
		parts = append(parts, "URL rewrite")
	}
	if cfg.RedirectWwwDomain != "" {
		parts = append(parts, "www redirect")
	}
	if len(parts) == 0 {
		return "effortless: viewer request"
	}
	return "effortless: " + strings.Join(parts, " + ")
}

// EnsureViewerRequestFunction creates or updates (when the code differs)
// and publishes the function; returns its ARN.
func (c *Clients) EnsureViewerRequestFunction(ctx context.Context, name string, cfg ViewerRequestConfig) (string, error) {
	code := GenerateViewerRequestCode(cfg)
	fnConfig := &types.FunctionConfig{Comment: str(viewerRequestComment(cfg)), Runtime: types.FunctionRuntimeCloudfrontJs20}

	list, err := c.CloudFront.ListFunctions(ctx, &cloudfront.ListFunctionsInput{})
	if err != nil {
		return "", err
	}
	if list.FunctionList != nil {
		for _, f := range list.FunctionList.Items {
			if deref(f.Name) != name {
				continue
			}
			arn := ""
			if f.FunctionMetadata != nil {
				arn = deref(f.FunctionMetadata.FunctionARN)
			}
			live, err := c.CloudFront.GetFunction(ctx, &cloudfront.GetFunctionInput{Name: str(name), Stage: types.FunctionStageLive})
			if err != nil {
				return "", err
			}
			if string(live.FunctionCode) == code {
				debugf("CloudFront Function %s is up to date, skipping update", name)
				return arn, nil
			}
			debugf("CloudFront Function %s code changed, updating...", name)
			updated, err := c.CloudFront.UpdateFunction(ctx, &cloudfront.UpdateFunctionInput{Name: str(name), IfMatch: live.ETag, FunctionConfig: fnConfig, FunctionCode: []byte(code)})
			if err != nil {
				return "", err
			}
			if _, err := c.CloudFront.PublishFunction(ctx, &cloudfront.PublishFunctionInput{Name: str(name), IfMatch: updated.ETag}); err != nil {
				return "", err
			}
			return arn, nil
		}
	}
	debugf("Creating CloudFront Function: %s", name)
	created, err := c.CloudFront.CreateFunction(ctx, &cloudfront.CreateFunctionInput{Name: str(name), FunctionConfig: fnConfig, FunctionCode: []byte(code)})
	if err != nil {
		return "", err
	}
	if _, err := c.CloudFront.PublishFunction(ctx, &cloudfront.PublishFunctionInput{Name: str(name), IfMatch: created.ETag}); err != nil {
		return "", err
	}
	return deref(created.FunctionSummary.FunctionMetadata.FunctionARN), nil
}

// ============ Distributions ============

// APIRoute sends a path pattern to a Lambda Function URL origin.
type APIRoute struct {
	Pattern      string
	OriginDomain string
}

// BucketOrigin serves a path pattern from another bucket, optionally behind
// signed cookies.
type BucketOrigin struct {
	OriginID     string
	BucketName   string
	BucketRegion string
	OACID        string
	PathPattern  string
	KeyGroupID   string
}

// DistributionInput is a static site's distribution.
type DistributionInput struct {
	Project      string
	Stage        string
	HandlerName  string
	BucketName   string
	BucketRegion string
	OACID        string
	Index        string
	Tags         Tags
	// URLRewriteFunctionArn and LambdaEdgeArn are the viewer-request hook:
	// a CloudFront Function or a Lambda@Edge version, never both.
	URLRewriteFunctionArn string
	LambdaEdgeArn         string
	Aliases               []string
	ACMCertificateArn     string
	APIRoutes             []APIRoute
	APICachePolicyID      string
	// ErrorPagePath is the S3 key served for 403/404 (non-SPA sites).
	ErrorPagePath string
	BucketOrigins []BucketOrigin
}

// Distribution is a distribution's identity.
type Distribution struct {
	ID         string
	Arn        string
	DomainName string
}

var allMethods = []types.Method{types.MethodGet, types.MethodHead, types.MethodOptions, types.MethodPut, types.MethodPost, types.MethodPatch, types.MethodDelete}
var cachedMethods = []types.Method{types.MethodGet, types.MethodHead}

func allowedMethods(methods []types.Method) *types.AllowedMethods {
	return &types.AllowedMethods{Quantity: i32(len(methods)), Items: methods, CachedMethods: &types.CachedMethods{Quantity: i32(2), Items: cachedMethods}}
}

func noFunctions() *types.FunctionAssociations {
	return &types.FunctionAssociations{Quantity: i32(0), Items: []types.FunctionAssociation{}}
}

func noLambdas() *types.LambdaFunctionAssociations {
	return &types.LambdaFunctionAssociations{Quantity: i32(0), Items: []types.LambdaFunctionAssociation{}}
}

func noHeaders() *types.CustomHeaders {
	return &types.CustomHeaders{Quantity: i32(0), Items: []types.OriginCustomHeader{}}
}

func customOrigin(id, domain string) types.Origin {
	return types.Origin{
		Id: str(id), DomainName: str(domain), OriginPath: str(""), ConnectionAttempts: i32(3), ConnectionTimeout: i32(10),
		CustomOriginConfig: &types.CustomOriginConfig{
			HTTPPort: i32(80), HTTPSPort: i32(443), OriginProtocolPolicy: types.OriginProtocolPolicyHttpsOnly,
			OriginSslProtocols: &types.OriginSslProtocols{Quantity: i32(1), Items: []types.SslProtocol{types.SslProtocolTLSv12}},
			OriginReadTimeout:  i32(30), OriginKeepaliveTimeout: i32(5),
		},
		CustomHeaders: noHeaders(),
	}
}

func s3Origin(id, bucket, region, oacID string) types.Origin {
	return types.Origin{
		Id: str(id), DomainName: str(bucket + ".s3." + region + ".amazonaws.com"), OriginPath: str(""),
		OriginAccessControlId: str(oacID), S3OriginConfig: &types.S3OriginConfig{OriginAccessIdentity: str("")}, CustomHeaders: noHeaders(),
	}
}

// apiOrigins assigns one origin per distinct API domain.
func apiOrigins(project, stage string, routes []APIRoute) (map[string]string, []types.Origin) {
	ids := map[string]string{}
	var origins []types.Origin
	for _, r := range routes {
		if _, ok := ids[r.OriginDomain]; ok {
			continue
		}
		id := "API-" + project + "-" + stage
		if len(ids) > 0 {
			id += "-" + strconv.Itoa(len(ids))
		}
		ids[r.OriginDomain] = id
		origins = append(origins, customOrigin(id, r.OriginDomain))
	}
	return ids, origins
}

func apiBehaviors(routes []APIRoute, originIDs map[string]string, cachePolicyID string) []types.CacheBehavior {
	var out []types.CacheBehavior
	for _, r := range routes {
		for _, pattern := range expandRoutePatterns([]string{r.Pattern}) {
			out = append(out, types.CacheBehavior{
				PathPattern: str(pattern), TargetOriginId: str(originIDs[r.OriginDomain]), ViewerProtocolPolicy: types.ViewerProtocolPolicyRedirectToHttps,
				AllowedMethods: allowedMethods(allMethods), Compress: boolp(true), SmoothStreaming: boolp(false),
				CachePolicyId: str(cachePolicyID), OriginRequestPolicyId: str(allViewerExceptHostPolicyID),
				FunctionAssociations: noFunctions(), LambdaFunctionAssociations: noLambdas(), FieldLevelEncryptionId: str(""),
			})
		}
	}
	return out
}

func viewerCertificate(acmArn string) *types.ViewerCertificate {
	if acmArn == "" {
		return nil
	}
	return &types.ViewerCertificate{ACMCertificateArn: str(acmArn), SSLSupportMethod: types.SSLSupportMethodSniOnly, MinimumProtocolVersion: types.MinimumProtocolVersionTLSv122021}
}

func aliasesOf(aliases []string) *types.Aliases {
	if len(aliases) == 0 {
		return &types.Aliases{Quantity: i32(0), Items: []string{}}
	}
	return &types.Aliases{Quantity: i32(len(aliases)), Items: aliases}
}

func cacheBehaviorsOf(items []types.CacheBehavior) *types.CacheBehaviors {
	if len(items) == 0 {
		return &types.CacheBehaviors{Quantity: i32(0), Items: []types.CacheBehavior{}}
	}
	return &types.CacheBehaviors{Quantity: i32(len(items)), Items: items}
}

func noErrorResponses() *types.CustomErrorResponses {
	return &types.CustomErrorResponses{Quantity: i32(0), Items: []types.CustomErrorResponse{}}
}

// EnsureDistribution creates a static site's distribution or updates the
// existing one (found by tags) when its config differs.
func (c *Clients) EnsureDistribution(ctx context.Context, project, stage string, in DistributionInput) (*Distribution, error) {
	comment := fmt.Sprintf("effortless: %s/%s/%s", in.Project, in.Stage, in.HandlerName)
	s3OriginID := "S3-" + in.BucketName
	s3OriginDomain := in.BucketName + ".s3." + in.BucketRegion + ".amazonaws.com"

	functions := noFunctions()
	lambdas := noLambdas()
	if in.LambdaEdgeArn != "" {
		lambdas = &types.LambdaFunctionAssociations{Quantity: i32(1), Items: []types.LambdaFunctionAssociation{{EventType: types.EventTypeViewerRequest, LambdaFunctionARN: str(in.LambdaEdgeArn), IncludeBody: boolp(false)}}}
	} else if in.URLRewriteFunctionArn != "" {
		functions = &types.FunctionAssociations{Quantity: i32(1), Items: []types.FunctionAssociation{{FunctionARN: str(in.URLRewriteFunctionArn), EventType: types.EventTypeViewerRequest}}}
	}

	apiOriginIDs, apiOriginItems := apiOrigins(in.Project, in.Stage, in.APIRoutes)
	origins := []types.Origin{s3Origin(s3OriginID, in.BucketName, in.BucketRegion, in.OACID)}
	origins = append(origins, apiOriginItems...)
	for _, bo := range in.BucketOrigins {
		origins = append(origins, s3Origin(bo.OriginID, bo.BucketName, bo.BucketRegion, bo.OACID))
	}

	apiItems := apiBehaviors(in.APIRoutes, apiOriginIDs, in.APICachePolicyID)
	behaviors := append([]types.CacheBehavior{}, apiItems...)
	for _, bo := range in.BucketOrigins {
		for _, pattern := range expandRoutePatterns([]string{bo.PathPattern}) {
			b := types.CacheBehavior{
				PathPattern: str(pattern), TargetOriginId: str(bo.OriginID), ViewerProtocolPolicy: types.ViewerProtocolPolicyRedirectToHttps,
				AllowedMethods: allowedMethods(cachedMethods), Compress: boolp(true), SmoothStreaming: boolp(false),
				CachePolicyId: str(cachingOptimizedPolicyID), ResponseHeadersPolicyId: str(securityHeadersPolicyID),
				FunctionAssociations: noFunctions(), LambdaFunctionAssociations: noLambdas(), FieldLevelEncryptionId: str(""),
			}
			if bo.KeyGroupID != "" {
				b.TrustedKeyGroups = &types.TrustedKeyGroups{Enabled: boolp(true), Quantity: i32(1), Items: []string{bo.KeyGroupID}}
			}
			behaviors = append(behaviors, b)
		}
	}

	errorResponses := noErrorResponses()
	if in.ErrorPagePath != "" {
		errorResponses = &types.CustomErrorResponses{Quantity: i32(2), Items: []types.CustomErrorResponse{
			{ErrorCode: i32(403), ResponseCode: str("404"), ResponsePagePath: str(in.ErrorPagePath), ErrorCachingMinTTL: i64(0)},
			{ErrorCode: i32(404), ResponseCode: str("404"), ResponsePagePath: str(in.ErrorPagePath), ErrorCachingMinTTL: i64(0)},
		}}
	}

	defaultBehavior := func(base *types.DefaultCacheBehavior) *types.DefaultCacheBehavior {
		b := &types.DefaultCacheBehavior{}
		if base != nil {
			*b = *base
		}
		b.TargetOriginId = str(s3OriginID)
		b.ViewerProtocolPolicy = types.ViewerProtocolPolicyRedirectToHttps
		b.AllowedMethods = allowedMethods(cachedMethods)
		b.Compress = boolp(true)
		b.CachePolicyId = str(cachingOptimizedPolicyID)
		b.ResponseHeadersPolicyId = str(securityHeadersPolicyID)
		b.FunctionAssociations = functions
		b.LambdaFunctionAssociations = lambdas
		b.ForwardedValues = nil
		b.MinTTL, b.DefaultTTL, b.MaxTTL = nil, nil, nil
		return b
	}

	existing, err := c.FindDistributionByTags(ctx, project, stage, in.HandlerName)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		cfgOut, err := c.CloudFront.GetDistributionConfig(ctx, &cloudfront.GetDistributionConfigInput{Id: str(existing.ID)})
		if err != nil {
			return nil, err
		}
		current := cfgOut.DistributionConfig
		if c.distributionNeedsUpdate(current, s3OriginDomain, in, functions, lambdas, len(origins), apiItems, apiOriginIDs, errorResponses) {
			debugf("CloudFront distribution %s config changed, updating...", existing.ID)
			updated := *current
			updated.Comment = str(comment)
			updated.Origins = &types.Origins{Quantity: i32(len(origins)), Items: origins}
			updated.DefaultCacheBehavior = defaultBehavior(current.DefaultCacheBehavior)
			updated.CacheBehaviors = cacheBehaviorsOf(behaviors)
			updated.Aliases = aliasesOf(in.Aliases)
			if cert := viewerCertificate(in.ACMCertificateArn); cert != nil {
				updated.ViewerCertificate = cert
			}
			updated.DefaultRootObject = str(in.Index)
			updated.CustomErrorResponses = errorResponses
			updated.Enabled = boolp(true)
			if _, err := c.CloudFront.UpdateDistribution(ctx, &cloudfront.UpdateDistributionInput{Id: str(existing.ID), IfMatch: cfgOut.ETag, DistributionConfig: &updated}); err != nil {
				return nil, err
			}
			if _, err := c.CloudFront.TagResource(ctx, &cloudfront.TagResourceInput{Resource: str(existing.Arn), Tags: cfTags(in.Tags)}); err != nil {
				return nil, err
			}
		} else {
			debugf("CloudFront distribution %s is up to date, skipping update", existing.ID)
		}
		return existing, nil
	}

	debugf("Creating CloudFront distribution (first deploy may take 5-15 minutes)...")
	distConfig := &types.DistributionConfig{
		CallerReference:      str(fmt.Sprintf("%s-%s-%s-%d", in.Project, in.Stage, in.HandlerName, time.Now().UnixMilli())),
		Comment:              str(comment),
		Origins:              &types.Origins{Quantity: i32(len(origins)), Items: origins},
		DefaultCacheBehavior: defaultBehavior(nil),
		CacheBehaviors:       cacheBehaviorsOf(behaviors),
		Aliases:              aliasesOf(in.Aliases),
		ViewerCertificate:    viewerCertificate(in.ACMCertificateArn),
		DefaultRootObject:    str(in.Index),
		Enabled:              boolp(true),
		CustomErrorResponses: errorResponses,
		PriceClass:           types.PriceClassPriceClassAll,
		HttpVersion:          types.HttpVersionHttp2and3,
	}
	return c.createDistribution(ctx, distConfig, in.Tags, in.Aliases)
}

// distributionNeedsUpdate compares what matters between the live config
// and the desired one.
func (c *Clients) distributionNeedsUpdate(current *types.DistributionConfig, s3OriginDomain string, in DistributionInput,
	functions *types.FunctionAssociations, lambdas *types.LambdaFunctionAssociations, originCount int,
	apiItems []types.CacheBehavior, apiOriginIDs map[string]string, errorResponses *types.CustomErrorResponses) bool {
	if current == nil || current.Origins == nil || len(current.Origins.Items) == 0 || current.DefaultCacheBehavior == nil {
		return true
	}
	origin := current.Origins.Items[0]
	dcb := current.DefaultCacheBehavior
	if deref(origin.DomainName) != s3OriginDomain || deref(origin.OriginAccessControlId) != in.OACID || deref(current.DefaultRootObject) != in.Index {
		return true
	}
	if deref(dcb.CachePolicyId) != cachingOptimizedPolicyID || deref(dcb.ResponseHeadersPolicyId) != securityHeadersPolicyID {
		return true
	}
	if quantity(current.CustomErrorResponses) != derefI32(errorResponses.Quantity) {
		return true
	}
	currentFnArn := ""
	currentFnCount := int32(0)
	if dcb.FunctionAssociations != nil {
		currentFnCount = derefI32(dcb.FunctionAssociations.Quantity)
		if len(dcb.FunctionAssociations.Items) > 0 {
			currentFnArn = deref(dcb.FunctionAssociations.Items[0].FunctionARN)
		}
	}
	if currentFnCount != derefI32(functions.Quantity) || currentFnArn != in.URLRewriteFunctionArn {
		return true
	}
	currentEdge := ""
	currentEdgeCount := int32(0)
	if dcb.LambdaFunctionAssociations != nil {
		currentEdgeCount = derefI32(dcb.LambdaFunctionAssociations.Quantity)
		if len(dcb.LambdaFunctionAssociations.Items) > 0 {
			currentEdge = deref(dcb.LambdaFunctionAssociations.Items[0].LambdaFunctionARN)
		}
	}
	if currentEdgeCount != derefI32(lambdas.Quantity) || currentEdge != in.LambdaEdgeArn {
		return true
	}
	var currentAliases []string
	if current.Aliases != nil {
		currentAliases = current.Aliases.Items
	}
	if !sameSet(currentAliases, in.Aliases) {
		return true
	}
	currentCert := ""
	if current.ViewerCertificate != nil {
		currentCert = deref(current.ViewerCertificate.ACMCertificateArn)
	}
	if currentCert != in.ACMCertificateArn {
		return true
	}
	if int(derefI32(current.Origins.Quantity)) != originCount {
		return true
	}
	var currentPatterns, desiredPatterns []string
	if current.CacheBehaviors != nil {
		for _, b := range current.CacheBehaviors.Items {
			currentPatterns = append(currentPatterns, deref(b.PathPattern))
		}
	}
	for _, b := range apiItems {
		desiredPatterns = append(desiredPatterns, deref(b.PathPattern))
	}
	sort.Strings(currentPatterns)
	sort.Strings(desiredPatterns)
	if !sameSet(currentPatterns, desiredPatterns) {
		return true
	}
	currentDomains := map[string]bool{}
	for _, o := range current.Origins.Items {
		currentDomains[deref(o.DomainName)] = true
	}
	for domain := range apiOriginIDs {
		if !currentDomains[domain] {
			return true
		}
	}
	return false
}

func quantity(r *types.CustomErrorResponses) int32 {
	if r == nil {
		return 0
	}
	return derefI32(r.Quantity)
}

// createDistribution creates with tags, retrying without aliases when the
// CNAME is still claimed by another distribution.
func (c *Clients) createDistribution(ctx context.Context, cfg *types.DistributionConfig, tags Tags, aliases []string) (*Distribution, error) {
	out, err := c.CloudFront.CreateDistributionWithTags(ctx, &cloudfront.CreateDistributionWithTagsInput{
		DistributionConfigWithTags: &types.DistributionConfigWithTags{DistributionConfig: cfg, Tags: cfTags(tags)},
	})
	if err != nil && isCode(err, "CNAMEAlreadyExists") {
		debugf("Domain %s is still associated with another CloudFront distribution; creating without custom domain", strings.Join(aliases, ", "))
		retry := *cfg
		retry.Aliases = aliasesOf(nil)
		out, err = c.CloudFront.CreateDistributionWithTags(ctx, &cloudfront.CreateDistributionWithTagsInput{
			DistributionConfigWithTags: &types.DistributionConfigWithTags{DistributionConfig: &retry, Tags: cfTags(tags)},
		})
	}
	if err != nil {
		return nil, err
	}
	return &Distribution{ID: deref(out.Distribution.Id), Arn: deref(out.Distribution.ARN), DomainName: deref(out.Distribution.DomainName)}, nil
}

// SsrDistributionInput is an SSR app's distribution: Lambda Function URL by
// default, S3 for the asset patterns.
type SsrDistributionInput struct {
	Project            string
	Stage              string
	HandlerName        string
	BucketName         string
	BucketRegion       string
	S3OACID            string
	LambdaOriginDomain string
	AssetPatterns      []string
	Tags               Tags
	Aliases            []string
	ACMCertificateArn  string
	APIRoutes          []APIRoute
	APICachePolicyID   string
}

// EnsureSsrDistribution creates or updates (always) an SSR distribution.
func (c *Clients) EnsureSsrDistribution(ctx context.Context, project, stage string, in SsrDistributionInput) (*Distribution, error) {
	comment := fmt.Sprintf("effortless: %s/%s/%s", in.Project, in.Stage, in.HandlerName)
	lambdaOriginID := "Lambda-" + in.Project + "-" + in.Stage + "-" + in.HandlerName
	s3OriginID := "S3-" + in.BucketName

	apiOriginIDs, apiOriginItems := apiOrigins(in.Project, in.Stage, in.APIRoutes)
	origins := []types.Origin{customOrigin(lambdaOriginID, in.LambdaOriginDomain), s3Origin(s3OriginID, in.BucketName, in.BucketRegion, in.S3OACID)}
	origins = append(origins, apiOriginItems...)

	defaultBehavior := &types.DefaultCacheBehavior{
		TargetOriginId: str(lambdaOriginID), ViewerProtocolPolicy: types.ViewerProtocolPolicyRedirectToHttps,
		AllowedMethods: allowedMethods(allMethods), Compress: boolp(true), SmoothStreaming: boolp(false),
		CachePolicyId: str(cachingDisabledPolicyID), OriginRequestPolicyId: str(allViewerExceptHostPolicyID), ResponseHeadersPolicyId: str(securityHeadersPolicyID),
		FunctionAssociations: noFunctions(), LambdaFunctionAssociations: noLambdas(), FieldLevelEncryptionId: str(""),
	}
	behaviors := apiBehaviors(in.APIRoutes, apiOriginIDs, in.APICachePolicyID)
	for _, pattern := range in.AssetPatterns {
		behaviors = append(behaviors, types.CacheBehavior{
			PathPattern: str(pattern), TargetOriginId: str(s3OriginID), ViewerProtocolPolicy: types.ViewerProtocolPolicyRedirectToHttps,
			AllowedMethods: allowedMethods(cachedMethods), Compress: boolp(true), SmoothStreaming: boolp(false),
			CachePolicyId: str(cachingOptimizedPolicyID), ResponseHeadersPolicyId: str(securityHeadersPolicyID),
			FunctionAssociations: noFunctions(), LambdaFunctionAssociations: noLambdas(), FieldLevelEncryptionId: str(""),
		})
	}

	existing, err := c.FindDistributionByTags(ctx, project, stage, in.HandlerName)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		cfgOut, err := c.CloudFront.GetDistributionConfig(ctx, &cloudfront.GetDistributionConfigInput{Id: str(existing.ID)})
		if err != nil {
			return nil, err
		}
		debugf("Updating SSR CloudFront distribution %s...", existing.ID)
		updated := *cfgOut.DistributionConfig
		updated.Comment = str(comment)
		updated.Origins = &types.Origins{Quantity: i32(len(origins)), Items: origins}
		updated.DefaultCacheBehavior = defaultBehavior
		updated.CacheBehaviors = cacheBehaviorsOf(behaviors)
		updated.Aliases = aliasesOf(in.Aliases)
		if cert := viewerCertificate(in.ACMCertificateArn); cert != nil {
			updated.ViewerCertificate = cert
		}
		updated.DefaultRootObject = str("")
		updated.Enabled = boolp(true)
		updated.CustomErrorResponses = noErrorResponses()
		if _, err := c.CloudFront.UpdateDistribution(ctx, &cloudfront.UpdateDistributionInput{Id: str(existing.ID), IfMatch: cfgOut.ETag, DistributionConfig: &updated}); err != nil {
			return nil, err
		}
		if _, err := c.CloudFront.TagResource(ctx, &cloudfront.TagResourceInput{Resource: str(existing.Arn), Tags: cfTags(in.Tags)}); err != nil {
			return nil, err
		}
		return existing, nil
	}

	debugf("Creating SSR CloudFront distribution (first deploy may take 5-15 minutes)...")
	distConfig := &types.DistributionConfig{
		CallerReference:      str(fmt.Sprintf("%s-%s-%s-%d", in.Project, in.Stage, in.HandlerName, time.Now().UnixMilli())),
		Comment:              str(comment),
		Origins:              &types.Origins{Quantity: i32(len(origins)), Items: origins},
		DefaultCacheBehavior: defaultBehavior,
		CacheBehaviors:       cacheBehaviorsOf(behaviors),
		Aliases:              aliasesOf(in.Aliases),
		ViewerCertificate:    viewerCertificate(in.ACMCertificateArn),
		DefaultRootObject:    str(""),
		Enabled:              boolp(true),
		CustomErrorResponses: noErrorResponses(),
		PriceClass:           types.PriceClassPriceClassAll,
		HttpVersion:          types.HttpVersionHttp2and3,
	}
	return c.createDistribution(ctx, distConfig, in.Tags, in.Aliases)
}

// FindDistributionByTags is the handler's distribution, found through the
// tagging API and confirmed to exist (stale tag entries are skipped).
func (c *Clients) FindDistributionByTags(ctx context.Context, project, stage, handlerName string) (*Distribution, error) {
	resources, err := c.resourcesByTags(ctx, c.TaggingGlobal, project, stage)
	if err != nil {
		return nil, err
	}
	for _, r := range resources {
		if !strings.Contains(r.Arn, ":distribution/") || r.Handler() != handlerName {
			continue
		}
		id := lastPathSegment(r.Arn)
		out, err := c.CloudFront.GetDistribution(ctx, &cloudfront.GetDistributionInput{Id: str(id)})
		if err != nil {
			if isNotFound(err) {
				debugf("Distribution %s no longer exists (stale tag), skipping", id)
				continue
			}
			return nil, err
		}
		return &Distribution{ID: id, Arn: deref(out.Distribution.ARN), DomainName: deref(out.Distribution.DomainName)}, nil
	}
	return nil, nil
}

// InvalidateDistribution invalidates everything.
func (c *Clients) InvalidateDistribution(ctx context.Context, id string) error {
	debugf("Invalidating CloudFront distribution: %s", id)
	_, err := c.CloudFront.CreateInvalidation(ctx, &cloudfront.CreateInvalidationInput{
		DistributionId:    str(id),
		InvalidationBatch: &types.InvalidationBatch{CallerReference: str(strconv.FormatInt(time.Now().UnixMilli(), 10)), Paths: &types.Paths{Quantity: i32(1), Items: []string{"/*"}}},
	})
	return err
}

// DisableAndDeleteDistribution disables, waits for the change to deploy,
// then deletes; missing is fine.
func (c *Clients) DisableAndDeleteDistribution(ctx context.Context, id string) error {
	debugf("Disabling CloudFront distribution: %s", id)
	cfgOut, err := c.CloudFront.GetDistributionConfig(ctx, &cloudfront.GetDistributionConfigInput{Id: str(id)})
	if err != nil {
		if isNotFound(err) {
			return nil
		}
		return err
	}
	etag := cfgOut.ETag
	if cfgOut.DistributionConfig.Enabled != nil && *cfgOut.DistributionConfig.Enabled {
		disabled := *cfgOut.DistributionConfig
		disabled.Enabled = boolp(false)
		out, err := c.CloudFront.UpdateDistribution(ctx, &cloudfront.UpdateDistributionInput{Id: str(id), IfMatch: etag, DistributionConfig: &disabled})
		if err != nil {
			return err
		}
		etag = out.ETag
		if err := c.waitForDistributionDeployed(ctx, id); err != nil {
			return err
		}
	}
	_, err = c.CloudFront.DeleteDistribution(ctx, &cloudfront.DeleteDistributionInput{Id: str(id), IfMatch: etag})
	return err
}

func (c *Clients) waitForDistributionDeployed(ctx context.Context, id string) error {
	debugf("Waiting for distribution %s to deploy (this may take several minutes)...", id)
	for i := 0; i < 45; i++ {
		out, err := c.CloudFront.GetDistribution(ctx, &cloudfront.GetDistributionInput{Id: str(id)})
		if err == nil && deref(out.Distribution.Status) == "Deployed" {
			return nil
		}
		sleep(ctx, 10*time.Second)
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return fmt.Errorf("distribution %s did not reach Deployed", id)
}

// CleanupOrphanedFunctions deletes CloudFront Functions named after the
// project stage that no distribution of the project uses any more.
func (c *Clients) CleanupOrphanedFunctions(ctx context.Context, project, stage string) error {
	prefix := project + "-" + stage + "-"
	list, err := c.CloudFront.ListFunctions(ctx, &cloudfront.ListFunctionsInput{})
	if err != nil || list.FunctionList == nil {
		return err
	}
	var ours []types.FunctionSummary
	for _, f := range list.FunctionList.Items {
		if strings.HasPrefix(deref(f.Name), prefix) {
			ours = append(ours, f)
		}
	}
	if len(ours) == 0 {
		return nil
	}
	resources, err := c.resourcesByTags(ctx, c.TaggingGlobal, project, stage)
	if err != nil {
		return err
	}
	active := map[string]bool{}
	for _, r := range resources {
		if !strings.Contains(r.Arn, ":distribution/") {
			continue
		}
		cfgOut, err := c.CloudFront.GetDistributionConfig(ctx, &cloudfront.GetDistributionConfigInput{Id: str(lastPathSegment(r.Arn))})
		if err != nil {
			continue
		}
		if dcb := cfgOut.DistributionConfig.DefaultCacheBehavior; dcb != nil && dcb.FunctionAssociations != nil {
			for _, a := range dcb.FunctionAssociations.Items {
				active[deref(a.FunctionARN)] = true
			}
		}
	}
	for _, f := range ours {
		if f.FunctionMetadata == nil || active[deref(f.FunctionMetadata.FunctionARN)] {
			continue
		}
		debugf("Deleting orphaned CloudFront Function: %s", deref(f.Name))
		desc, err := c.CloudFront.DescribeFunction(ctx, &cloudfront.DescribeFunctionInput{Name: f.Name, Stage: types.FunctionStageLive})
		if err != nil {
			continue
		}
		_, _ = c.CloudFront.DeleteFunction(ctx, &cloudfront.DeleteFunctionInput{Name: f.Name, IfMatch: desc.ETag})
	}
	return nil
}

// EnsureApiCachePolicy is the cache policy for API routes: DefaultTTL 0, but
// origin Cache-Control headers are honoured up to a day.
func (c *Clients) EnsureApiCachePolicy(ctx context.Context) (string, error) {
	list, err := c.CloudFront.ListCachePolicies(ctx, &cloudfront.ListCachePoliciesInput{Type: types.CachePolicyTypeCustom})
	if err != nil {
		return "", err
	}
	if list.CachePolicyList != nil {
		for _, item := range list.CachePolicyList.Items {
			if item.CachePolicy != nil && item.CachePolicy.CachePolicyConfig != nil && deref(item.CachePolicy.CachePolicyConfig.Name) == apiCachePolicyName {
				return deref(item.CachePolicy.Id), nil
			}
		}
	}
	debugf("Creating CloudFront cache policy: %s", apiCachePolicyName)
	out, err := c.CloudFront.CreateCachePolicy(ctx, &cloudfront.CreateCachePolicyInput{CachePolicyConfig: &types.CachePolicyConfig{
		Name: str(apiCachePolicyName), Comment: str("Effortless-AWS: Respects origin Cache-Control headers for API routes (DefaultTTL=0)"),
		DefaultTTL: i64(0), MinTTL: i64(0), MaxTTL: i64(86400),
		ParametersInCacheKeyAndForwardedToOrigin: &types.ParametersInCacheKeyAndForwardedToOrigin{
			EnableAcceptEncodingGzip: boolp(true), EnableAcceptEncodingBrotli: boolp(true),
			HeadersConfig:      &types.CachePolicyHeadersConfig{HeaderBehavior: types.CachePolicyHeaderBehaviorNone},
			CookiesConfig:      &types.CachePolicyCookiesConfig{CookieBehavior: types.CachePolicyCookieBehaviorNone},
			QueryStringsConfig: &types.CachePolicyQueryStringsConfig{QueryStringBehavior: types.CachePolicyQueryStringBehaviorAll},
		},
	}})
	if err != nil {
		return "", err
	}
	return deref(out.CachePolicy.Id), nil
}
