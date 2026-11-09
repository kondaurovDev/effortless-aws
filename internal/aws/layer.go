package aws

import (
	"context"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/lambda"
	"github.com/aws/aws-sdk-go-v2/service/lambda/types"

	"github.com/kondaurovDev/effortless-aws/internal/build"
)

// LayerInput is the dependency layer of a project stage.
type LayerInput struct {
	Project string
	Stage   string
	Region  string
	// DepsDir holds the package.json whose dependencies go in the layer.
	DepsDir string
}

// LayerStatus says whether the layer was published or an earlier version
// with the same hash was reused.
type LayerStatus string

const (
	LayerCreated LayerStatus = "created"
	LayerCached  LayerStatus = "cached"
)

// LayerResult is the published (or reused) layer version.
type LayerResult struct {
	LayerVersionArn string
	Version         int64
	Hash            string
	Status          LayerStatus
	// External are the packages the layer carries: bundles import them at
	// runtime instead of inlining them.
	External []string
	// Warnings are dependency problems worth showing after the deploy.
	Warnings []string
}

// maxDirectLayerUpload is the largest zip Lambda takes inline; bigger ones
// go through S3.
const maxDirectLayerUpload = 50 * 1024 * 1024

// LayerName is the layer's name for a project stage.
func LayerName(project, stage string) string { return project + "-" + stage + "-deps" }

// findLayerByHash is the version whose description carries the hash, or nil.
func (c *Clients) findLayerByHash(ctx context.Context, layerName, hash string) (*types.LayerVersionsListItem, error) {
	out, err := c.Lambda.ListLayerVersions(ctx, &lambda.ListLayerVersionsInput{LayerName: str(layerName)})
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	for _, v := range out.LayerVersions {
		if strings.Contains(deref(v.Description), "hash:"+hash) {
			return &v, nil
		}
	}
	return nil, nil
}

// EnsureLayer publishes the dependency layer unless a version with the same
// dependency hash exists. Nil result means the project has no production
// dependencies (or their hash cannot be computed; then a warning says why).
func (c *Clients) EnsureLayer(ctx context.Context, in LayerInput) (*LayerResult, error) {
	warnings := build.CheckDependencyWarnings(in.DepsDir)
	for i := range warnings {
		warnings[i] = "[layer] " + warnings[i]
	}
	deps, err := build.ReadProductionDependencies(in.DepsDir)
	if err != nil || len(deps) == 0 {
		debugf("No production dependencies, skipping layer creation")
		if len(warnings) > 0 {
			return &LayerResult{Warnings: warnings}, nil
		}
		return nil, nil
	}
	hash, err := build.ComputeLockfileHash(in.DepsDir)
	if err != nil {
		warnings = append(warnings, fmt.Sprintf("Cannot compute lockfile hash: %v, skipping layer", err))
		return &LayerResult{Warnings: warnings}, nil
	}
	layerName := LayerName(in.Project, in.Stage)
	packages := build.CollectLayerPackages(in.DepsDir, deps)
	for _, w := range packages.Warnings {
		warnings = append(warnings, "[layer] "+w)
	}

	if existing, err := c.findLayerByHash(ctx, layerName, hash); err != nil {
		return nil, err
	} else if existing != nil {
		debugf("Layer %s with hash %s already exists (version %d)", layerName, hash, existing.Version)
		return &LayerResult{LayerVersionArn: deref(existing.LayerVersionArn), Version: existing.Version, Hash: hash, Status: LayerCached, External: packages.Packages, Warnings: warnings}, nil
	}

	debugf("Creating layer %s with %d packages (hash: %s)", layerName, len(packages.Packages), hash)
	zipped, err := build.CreateLayerZip(in.DepsDir, packages.Packages, packages.ResolvedPaths)
	if err != nil {
		return nil, err
	}
	if len(zipped.SkippedPackages) > 0 {
		skipped := zipped.SkippedPackages
		if len(skipped) > 10 {
			skipped = append(skipped[:10:10], "...")
		}
		warnings = append(warnings, fmt.Sprintf("Skipped %d packages (not found): %s", len(zipped.SkippedPackages), strings.Join(skipped, ", ")))
	}
	debugf("Layer zip size: %.2f MB (%d packages)", float64(len(zipped.Content))/1024/1024, len(zipped.IncludedPackages))

	content := &types.LayerVersionContentInput{ZipFile: zipped.Content}
	if len(zipped.Content) > maxDirectLayerUpload {
		bucket := in.Project + "-" + in.Stage + "-deploy-artifacts"
		key := "layers/" + layerName + "-" + hash + ".zip"
		debugf("Layer zip too large for direct upload, uploading to s3://%s/%s", bucket, key)
		if err := c.EnsurePrivateBucket(ctx, bucket, in.Region); err != nil {
			return nil, err
		}
		if err := c.PutObjectRaw(ctx, bucket, key, zipped.Content); err != nil {
			return nil, err
		}
		content = &types.LayerVersionContentInput{S3Bucket: str(bucket), S3Key: str(key)}
	}
	published, err := c.Lambda.PublishLayerVersion(ctx, &lambda.PublishLayerVersionInput{
		LayerName:               str(layerName),
		Description:             str("effortless deps layer hash:" + hash),
		Content:                 content,
		CompatibleRuntimes:      []types.Runtime{NodeRuntime},
		CompatibleArchitectures: []types.Architecture{types.ArchitectureArm64},
	})
	if err != nil {
		return nil, err
	}
	debugf("Published layer version %d", published.Version)
	return &LayerResult{LayerVersionArn: deref(published.LayerVersionArn), Version: published.Version, Hash: hash, Status: LayerCreated, External: packages.Packages, Warnings: warnings}, nil
}

// LayerVersion is one published version of a layer.
type LayerVersion struct {
	LayerName   string
	Version     int64
	Description string
	CreatedDate string
	Arn         string
}

// ListLayerVersions lists a layer's versions; none when the layer is absent.
func (c *Clients) ListLayerVersions(ctx context.Context, layerName string) ([]LayerVersion, error) {
	out, err := c.Lambda.ListLayerVersions(ctx, &lambda.ListLayerVersionsInput{LayerName: str(layerName)})
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	versions := make([]LayerVersion, 0, len(out.LayerVersions))
	for _, v := range out.LayerVersions {
		versions = append(versions, LayerVersion{LayerName: layerName, Version: v.Version, Description: deref(v.Description), CreatedDate: deref(v.CreatedDate), Arn: deref(v.LayerVersionArn)})
	}
	return versions, nil
}

// DeleteLayerVersion deletes one version.
func (c *Clients) DeleteLayerVersion(ctx context.Context, layerName string, version int64) error {
	debugf("Deleting layer %s version %d", layerName, version)
	_, err := c.Lambda.DeleteLayerVersion(ctx, &lambda.DeleteLayerVersionInput{LayerName: str(layerName), VersionNumber: i64(version)})
	return err
}

// DeleteAllLayerVersions deletes every version and returns how many.
func (c *Clients) DeleteAllLayerVersions(ctx context.Context, layerName string) (int, error) {
	versions, err := c.ListLayerVersions(ctx, layerName)
	if err != nil {
		return 0, err
	}
	for _, v := range versions {
		if err := c.DeleteLayerVersion(ctx, layerName, v.Version); err != nil {
			return 0, err
		}
	}
	return len(versions), nil
}
