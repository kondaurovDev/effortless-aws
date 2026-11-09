package aws

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// contentTypes maps extensions for uploads; the same table the runtime's
// app wrapper serves with.
var contentTypes = map[string]string{
	".html": "text/html; charset=utf-8", ".htm": "text/html; charset=utf-8", ".css": "text/css; charset=utf-8",
	".js": "application/javascript; charset=utf-8", ".mjs": "application/javascript; charset=utf-8",
	".json": "application/json; charset=utf-8", ".xml": "application/xml; charset=utf-8", ".txt": "text/plain; charset=utf-8",
	".csv": "text/csv; charset=utf-8", ".md": "text/markdown; charset=utf-8", ".svg": "image/svg+xml; charset=utf-8",
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp",
	".avif": "image/avif", ".ico": "image/x-icon", ".bmp": "image/bmp", ".woff": "font/woff", ".woff2": "font/woff2",
	".ttf": "font/ttf", ".otf": "font/otf", ".eot": "application/vnd.ms-fontobject", ".mp4": "video/mp4",
	".webm": "video/webm", ".mp3": "audio/mpeg", ".ogg": "audio/ogg", ".pdf": "application/pdf",
	".wasm": "application/wasm", ".map": "application/json", ".gz": "application/gzip", ".zip": "application/zip",
}

func contentTypeFor(key string) string {
	if ct, ok := contentTypes[strings.ToLower(filepath.Ext(key))]; ok {
		return ct
	}
	return "application/octet-stream"
}

func s3Tags(tags Tags) []types.Tag {
	out := make([]types.Tag, 0, len(tags))
	for _, k := range tags.keys() {
		out = append(out, types.Tag{Key: str(k), Value: str(tags[k])})
	}
	return out
}

// BucketResult is the bucket's ARN and whether it was just created.
type BucketResult struct {
	Arn     string
	Created bool
}

// EnsureBucket creates the bucket when missing, blocks public access and
// tags it.
func (c *Clients) EnsureBucket(ctx context.Context, name, region string, tags Tags) (*BucketResult, error) {
	exists := true
	if _, err := c.S3.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: str(name)}); err != nil {
		exists = false
	}
	if !exists {
		debugf("Creating S3 bucket: %s", name)
		input := &s3.CreateBucketInput{Bucket: str(name)}
		if region != "us-east-1" {
			input.CreateBucketConfiguration = &types.CreateBucketConfiguration{LocationConstraint: types.BucketLocationConstraint(region)}
		}
		if _, err := c.S3.CreateBucket(ctx, input); err != nil && !isConflict(err) {
			return nil, err
		}
	} else {
		debugf("S3 bucket %s already exists", name)
	}
	if _, err := c.S3.PutPublicAccessBlock(ctx, &s3.PutPublicAccessBlockInput{
		Bucket: str(name),
		PublicAccessBlockConfiguration: &types.PublicAccessBlockConfiguration{
			BlockPublicAcls: boolp(true), IgnorePublicAcls: boolp(true), BlockPublicPolicy: boolp(true), RestrictPublicBuckets: boolp(true),
		},
	}); err != nil {
		return nil, err
	}
	if len(tags) > 0 {
		if _, err := c.S3.PutBucketTagging(ctx, &s3.PutBucketTaggingInput{Bucket: str(name), Tagging: &types.Tagging{TagSet: s3Tags(tags)}}); err != nil {
			return nil, err
		}
	}
	return &BucketResult{Arn: "arn:aws:s3:::" + name, Created: !exists}, nil
}

// listObjects maps every key in the bucket to its ETag.
func (c *Clients) listObjects(ctx context.Context, bucket string) (map[string]string, error) {
	out := map[string]string{}
	var token *string
	for {
		page, err := c.S3.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: str(bucket), ContinuationToken: token})
		if err != nil {
			return nil, err
		}
		for _, obj := range page.Contents {
			if obj.Key != nil {
				out[*obj.Key] = deref(obj.ETag)
			}
		}
		if page.IsTruncated == nil || !*page.IsTruncated {
			return out, nil
		}
		token = page.NextContinuationToken
	}
}

// localFiles maps keys (relative paths with "/") to absolute paths.
func localFiles(dir string) (map[string]string, error) {
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = path
		return nil
	})
	return out, err
}

func sortedKeysOf(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// SyncResult counts what SyncFiles did.
type SyncResult struct {
	Uploaded     int
	Deleted      int
	Unchanged    int
	UploadedKeys []string
}

// SyncFiles makes the bucket mirror the directory: changed files (by MD5
// against the ETag) are uploaded with content type and cache headers, keys
// no longer present are deleted — except under `_effortless/`, which the
// deploy owns.
func (c *Clients) SyncFiles(ctx context.Context, bucket, sourceDir string) (*SyncResult, error) {
	existing, err := c.listObjects(ctx, bucket)
	if err != nil {
		return nil, err
	}
	local, err := localFiles(sourceDir)
	if err != nil {
		return nil, err
	}
	result := &SyncResult{}
	for _, key := range sortedKeysOf(local) {
		content, err := os.ReadFile(local[key])
		if err != nil {
			return nil, err
		}
		sum := md5.Sum(content)
		if existing[key] == `"`+hex.EncodeToString(sum[:])+`"` {
			result.Unchanged++
			continue
		}
		cache := "public, max-age=31536000, immutable"
		if ext := strings.ToLower(filepath.Ext(key)); ext == ".html" || ext == ".htm" {
			cache = "public, max-age=0, must-revalidate"
		}
		if _, err := c.S3.PutObject(ctx, &s3.PutObjectInput{
			Bucket: str(bucket), Key: str(key), Body: bytes.NewReader(content), ContentType: str(contentTypeFor(key)), CacheControl: str(cache),
		}); err != nil {
			return nil, err
		}
		result.Uploaded++
		result.UploadedKeys = append(result.UploadedKeys, key)
	}
	var stale []string
	for key := range existing {
		if _, ok := local[key]; !ok && !strings.HasPrefix(key, "_effortless/") {
			stale = append(stale, key)
		}
	}
	sort.Strings(stale)
	if err := c.deleteKeys(ctx, bucket, stale); err != nil {
		return nil, err
	}
	result.Deleted = len(stale)
	debugf("S3 sync: %d uploaded, %d deleted, %d unchanged", result.Uploaded, result.Deleted, result.Unchanged)
	return result, nil
}

// deleteKeys removes keys in batches of 1000.
func (c *Clients) deleteKeys(ctx context.Context, bucket string, keys []string) error {
	for i := 0; i < len(keys); i += 1000 {
		end := i + 1000
		if end > len(keys) {
			end = len(keys)
		}
		objects := make([]types.ObjectIdentifier, 0, end-i)
		for _, key := range keys[i:end] {
			objects = append(objects, types.ObjectIdentifier{Key: str(key)})
		}
		if _, err := c.S3.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: str(bucket), Delete: &types.Delete{Objects: objects, Quiet: boolp(true)}}); err != nil {
			return err
		}
	}
	return nil
}

// SeedResult counts what SeedFiles did.
type SeedResult struct {
	Uploaded int
	Skipped  int
}

// SeedFiles uploads the directory's files that the bucket does not have
// yet; existing keys are left alone.
func (c *Clients) SeedFiles(ctx context.Context, bucket, sourceDir string) (*SeedResult, error) {
	existing, err := c.listObjects(ctx, bucket)
	if err != nil {
		return nil, err
	}
	local, err := localFiles(sourceDir)
	if err != nil {
		return nil, err
	}
	result := &SeedResult{}
	for _, key := range sortedKeysOf(local) {
		if _, ok := existing[key]; ok {
			result.Skipped++
			continue
		}
		content, err := os.ReadFile(local[key])
		if err != nil {
			return nil, err
		}
		if _, err := c.S3.PutObject(ctx, &s3.PutObjectInput{Bucket: str(bucket), Key: str(key), Body: bytes.NewReader(content), ContentType: str(contentTypeFor(key))}); err != nil {
			return nil, err
		}
		result.Uploaded++
	}
	debugf("S3 seed: %d uploaded, %d skipped (already exist)", result.Uploaded, result.Skipped)
	return result, nil
}

// PutObject uploads one object; an empty cache control means
// "public, max-age=0, must-revalidate".
func (c *Clients) PutObject(ctx context.Context, bucket, key string, body []byte, contentType, cacheControl string) error {
	if cacheControl == "" {
		cacheControl = "public, max-age=0, must-revalidate"
	}
	_, err := c.S3.PutObject(ctx, &s3.PutObjectInput{Bucket: str(bucket), Key: str(key), Body: bytes.NewReader(body), ContentType: str(contentType), CacheControl: str(cacheControl)})
	return err
}

// PutObjectRaw uploads bytes with no content type or cache headers (code
// bundles).
func (c *Clients) PutObjectRaw(ctx context.Context, bucket, key string, body []byte) error {
	_, err := c.S3.PutObject(ctx, &s3.PutObjectInput{Bucket: str(bucket), Key: str(key), Body: bytes.NewReader(body)})
	return err
}

// GetObject reads one object; (nil, nil) when the key is absent.
func (c *Clients) GetObject(ctx context.Context, bucket, key string) ([]byte, error) {
	out, err := c.S3.GetObject(ctx, &s3.GetObjectInput{Bucket: str(bucket), Key: str(key)})
	if err != nil {
		if isNotFound(err) || isCode(err, "NoSuchKey") {
			return nil, nil
		}
		return nil, err
	}
	defer out.Body.Close()
	return io.ReadAll(out.Body)
}

// PutBucketPolicyForOAC lets one CloudFront distribution read the bucket.
func (c *Clients) PutBucketPolicyForOAC(ctx context.Context, bucket, distributionArn string) error {
	policy, _ := json.Marshal(map[string]any{
		"Version": "2012-10-17",
		"Statement": []map[string]any{{
			"Sid": "AllowCloudFrontServicePrincipalReadOnly", "Effect": "Allow",
			"Principal": map[string]any{"Service": "cloudfront.amazonaws.com"},
			"Action":    "s3:GetObject", "Resource": "arn:aws:s3:::" + bucket + "/*",
			"Condition": map[string]any{"StringEquals": map[string]any{"AWS:SourceArn": distributionArn}},
		}},
	})
	_, err := c.S3.PutBucketPolicy(ctx, &s3.PutBucketPolicyInput{Bucket: str(bucket), Policy: str(string(policy))})
	return err
}

// EmptyBucket deletes every object.
func (c *Clients) EmptyBucket(ctx context.Context, bucket string) error {
	existing, err := c.listObjects(ctx, bucket)
	if err != nil {
		return err
	}
	return c.deleteKeys(ctx, bucket, sortedKeysOf(existing))
}

// DeleteBucket empties and deletes the bucket; missing is fine.
func (c *Clients) DeleteBucket(ctx context.Context, bucket string) error {
	debugf("Deleting S3 bucket: %s", bucket)
	if err := c.EmptyBucket(ctx, bucket); err != nil && !isNotFound(err) {
		return err
	}
	if _, err := c.S3.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: str(bucket)}); err != nil && !isNotFound(err) {
		return err
	}
	return nil
}

// EnsureBucketNotification sends the bucket's object events to a function.
func (c *Clients) EnsureBucketNotification(ctx context.Context, bucket, functionArn string, events []string, prefix, suffix string) error {
	var rules []types.FilterRule
	if prefix != "" {
		rules = append(rules, types.FilterRule{Name: types.FilterRuleNamePrefix, Value: str(prefix)})
	}
	if suffix != "" {
		rules = append(rules, types.FilterRule{Name: types.FilterRuleNameSuffix, Value: str(suffix)})
	}
	cfg := types.LambdaFunctionConfiguration{LambdaFunctionArn: str(functionArn)}
	for _, e := range events {
		cfg.Events = append(cfg.Events, types.Event(e))
	}
	if len(rules) > 0 {
		cfg.Filter = &types.NotificationConfigurationFilter{Key: &types.S3KeyFilter{FilterRules: rules}}
	}
	_, err := c.S3.PutBucketNotificationConfiguration(ctx, &s3.PutBucketNotificationConfigurationInput{
		Bucket: str(bucket), NotificationConfiguration: &types.NotificationConfiguration{LambdaFunctionConfigurations: []types.LambdaFunctionConfiguration{cfg}},
	})
	if err == nil {
		debugf("S3 bucket notification configured for %s", bucket)
	}
	return err
}

// ClearBucketNotification removes all event notifications (resource-only
// mode).
func (c *Clients) ClearBucketNotification(ctx context.Context, bucket string) error {
	_, err := c.S3.PutBucketNotificationConfiguration(ctx, &s3.PutBucketNotificationConfigurationInput{
		Bucket: str(bucket), NotificationConfiguration: &types.NotificationConfiguration{},
	})
	return err
}

// BucketExists says whether the bucket is reachable.
func (c *Clients) BucketExists(ctx context.Context, bucket string) bool {
	_, err := c.S3.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: str(bucket)})
	return err == nil
}

// EnsurePrivateBucket creates a bucket with public access blocked and no
// tags (deploy artifacts).
func (c *Clients) EnsurePrivateBucket(ctx context.Context, name, region string) error {
	_, err := c.EnsureBucket(ctx, name, region, nil)
	return err
}
