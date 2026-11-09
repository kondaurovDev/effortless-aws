package aws

import (
	"context"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi"
	"github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi/types"
)

// TaggedResource is an ARN with its tags.
type TaggedResource struct {
	Arn  string
	Tags map[string]string
}

// Handler is the resource's effortless:handler tag.
func (r TaggedResource) Handler() string { return r.Tags["effortless:handler"] }

func (c *Clients) resourcesByTags(ctx context.Context, client *resourcegroupstaggingapi.Client, project, stage string) ([]TaggedResource, error) {
	filters := []types.TagFilter{
		{Key: str("effortless:project"), Values: []string{project}},
		{Key: str("effortless:stage"), Values: []string{stage}},
	}
	var out []TaggedResource
	var token *string
	for {
		page, err := client.GetResources(ctx, &resourcegroupstaggingapi.GetResourcesInput{TagFilters: filters, PaginationToken: token})
		if err != nil {
			return nil, err
		}
		for _, r := range page.ResourceTagMappingList {
			tags := map[string]string{}
			for _, t := range r.Tags {
				tags[deref(t.Key)] = deref(t.Value)
			}
			out = append(out, TaggedResource{Arn: deref(r.ResourceARN), Tags: tags})
		}
		if page.PaginationToken == nil || *page.PaginationToken == "" {
			return out, nil
		}
		token = page.PaginationToken
	}
}

// ResourcesByTags lists the project/stage's resources in the project's
// region.
func (c *Clients) ResourcesByTags(ctx context.Context, project, stage string) ([]TaggedResource, error) {
	return c.resourcesByTags(ctx, c.Tagging, project, stage)
}

// AllResourcesByTags adds the global region's resources (CloudFront, IAM),
// de-duplicated by ARN.
func (c *Clients) AllResourcesByTags(ctx context.Context, project, stage string) ([]TaggedResource, error) {
	regional, err := c.ResourcesByTags(ctx, project, stage)
	if err != nil {
		return nil, err
	}
	if c.Region == GlobalRegion {
		return regional, nil
	}
	global, err := c.resourcesByTags(ctx, c.TaggingGlobal, project, stage)
	if err != nil {
		return regional, nil
	}
	seen := map[string]bool{}
	for _, r := range regional {
		seen[r.Arn] = true
	}
	for _, r := range global {
		if !seen[r.Arn] {
			regional = append(regional, r)
		}
	}
	return regional, nil
}

// FindHandlerResourceArns lists a handler's resources whose ARN starts with
// the prefix, across both regions — for resources whose names cannot be
// derived (CloudFront distributions, SES identities).
func (c *Clients) FindHandlerResourceArns(ctx context.Context, project, stage, handler, arnPrefix string) ([]string, error) {
	resources, err := c.AllResourcesByTags(ctx, project, stage)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range resources {
		if strings.HasPrefix(r.Arn, arnPrefix) && r.Handler() == handler {
			out = append(out, r.Arn)
		}
	}
	return out, nil
}
