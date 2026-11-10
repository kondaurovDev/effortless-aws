package deploy

import (
	"context"
	"sort"
	"strings"

	"github.com/kondaurovDev/effortless-aws/internal/aws"
	"github.com/kondaurovDev/effortless-aws/internal/discover"
)

// The resource registry: what AWS resources each handler type creates and
// how to delete them. Cleanup is name-based — the names follow the
// {project}-{stage}-{handler} convention — except where a name cannot be
// derived (CloudFront distributions), which are found by tag. Everything a deploy creates must be listed here, or cleanup misses it.

// NameCtx identifies a handler's resources.
type NameCtx struct {
	Project string
	Stage   string
	Handler string
}

func (c NameCtx) std() string { return aws.StdName(c.Project, c.Stage, c.Handler) }

// ResourceSpec is one resource of a handler type.
type ResourceSpec struct {
	Type  string
	Label string
	// Order: lower deletes first.
	Order int
	Name  func(NameCtx) string
	// Delete removes the resource; a missing one is not an error.
	Delete func(context.Context, *aws.Clients, NameCtx) error
	// RequiresHandler marks resources that exist only with a Lambda: they
	// are removed when a handler switches to resource-only mode.
	RequiresHandler bool
}

const (
	orderLambda      = 20
	orderScheduler   = 30
	orderSQS         = 40
	orderCloudFront  = 50
	orderDynamoDB    = 70
	orderS3          = 80
	orderLambdaLayer = 120
	orderIAMRole     = 130
)

func stdName(c NameCtx) string { return c.std() }
func suffixed(suffix string) func(NameCtx) string {
	return func(c NameCtx) string { return c.std() + suffix }
}
func byTag(NameCtx) string { return "(by tag)" }

func deleteLambda(ctx context.Context, cl *aws.Clients, c NameCtx) error {
	return cl.DeleteLambda(ctx, c.std())
}
func deleteRole(suffix string) func(context.Context, *aws.Clients, NameCtx) error {
	return func(ctx context.Context, cl *aws.Clients, c NameCtx) error { return cl.DeleteRole(ctx, c.std()+suffix) }
}
func deleteCloudFrontByTag(ctx context.Context, cl *aws.Clients, c NameCtx) error {
	arns, err := cl.FindHandlerResourceArns(ctx, c.Project, c.Stage, c.Handler, "arn:aws:cloudfront:")
	if err != nil {
		return err
	}
	for _, arn := range arns {
		if err := cl.DisableAndDeleteDistribution(ctx, arn[strings.LastIndex(arn, "/")+1:]); err != nil {
			return err
		}
	}
	return nil
}

// Resources lists each handler type's resources.
var Resources = map[discover.HandlerType][]ResourceSpec{
	discover.Table: {
		{Type: "lambda", Label: "Lambda", Order: orderLambda, Name: stdName, Delete: deleteLambda, RequiresHandler: true},
		{Type: "sqs", Label: "Stream DLQ", Order: orderSQS, Name: suffixed("-dlq"), Delete: func(ctx context.Context, cl *aws.Clients, c NameCtx) error {
			return cl.DeleteStandardQueue(ctx, c.std()+"-dlq")
		}, RequiresHandler: true},
		{Type: "dynamodb", Label: "DynamoDB Table", Order: orderDynamoDB, Name: stdName, Delete: func(ctx context.Context, cl *aws.Clients, c NameCtx) error { return cl.DeleteTable(ctx, c.std()) }},
		{Type: "iam-role", Label: "IAM Role", Order: orderIAMRole, Name: suffixed("-role"), Delete: deleteRole("-role"), RequiresHandler: true},
	},
	discover.API: {
		{Type: "lambda", Label: "Lambda", Order: orderLambda, Name: stdName, Delete: deleteLambda},
		{Type: "iam-role", Label: "IAM Role", Order: orderIAMRole, Name: suffixed("-role"), Delete: deleteRole("-role")},
	},
	discover.Cron: {
		{Type: "lambda", Label: "Lambda", Order: orderLambda, Name: stdName, Delete: deleteLambda},
		{Type: "scheduler", Label: "EventBridge Schedule", Order: orderScheduler, Name: stdName, Delete: func(ctx context.Context, cl *aws.Clients, c NameCtx) error { return cl.DeleteSchedule(ctx, c.std()) }},
		{Type: "iam-role", Label: "Lambda IAM Role", Order: orderIAMRole, Name: suffixed("-role"), Delete: deleteRole("-role")},
		{Type: "iam-role", Label: "Scheduler IAM Role", Order: orderIAMRole, Name: suffixed("-scheduler-role"), Delete: deleteRole("-scheduler-role")},
	},
	discover.Queue: {
		{Type: "lambda", Label: "Lambda", Order: orderLambda, Name: stdName, Delete: deleteLambda, RequiresHandler: true},
		{Type: "sqs", Label: "SQS FIFO Queue + DLQ", Order: orderSQS, Name: stdName, Delete: func(ctx context.Context, cl *aws.Clients, c NameCtx) error { return cl.DeleteFifoQueue(ctx, c.std()) }},
		{Type: "iam-role", Label: "IAM Role", Order: orderIAMRole, Name: suffixed("-role"), Delete: deleteRole("-role"), RequiresHandler: true},
	},
	discover.Bucket: {
		{Type: "lambda", Label: "Lambda", Order: orderLambda, Name: stdName, Delete: deleteLambda, RequiresHandler: true},
		{Type: "s3-bucket", Label: "S3 Bucket", Order: orderS3, Name: func(c NameCtx) string { return strings.ToLower(c.std()) }, Delete: func(ctx context.Context, cl *aws.Clients, c NameCtx) error {
			return cl.DeleteBucket(ctx, strings.ToLower(c.std()))
		}},
		{Type: "iam-role", Label: "IAM Role", Order: orderIAMRole, Name: suffixed("-role"), Delete: deleteRole("-role"), RequiresHandler: true},
	},
	discover.StaticSite: {
		{Type: "cloudfront-distribution", Label: "CloudFront Distribution", Order: orderCloudFront, Name: byTag, Delete: deleteCloudFrontByTag},
		{Type: "s3-bucket", Label: "S3 Bucket", Order: orderS3, Name: func(c NameCtx) string { return strings.ToLower(c.std() + "-site") }, Delete: func(ctx context.Context, cl *aws.Clients, c NameCtx) error {
			return cl.DeleteBucket(ctx, strings.ToLower(c.std()+"-site"))
		}},
	},
}

func sortedSpecs(specs []ResourceSpec) []ResourceSpec {
	out := append([]ResourceSpec{}, specs...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Order < out[j].Order })
	return out
}

// DeleteHandlerResources deletes everything a handler made, in order.
// Failures are reported as warnings through onError and do not stop the
// rest.
func DeleteHandlerResources(ctx context.Context, cl *aws.Clients, typ discover.HandlerType, c NameCtx, onError func(label, name string, err error)) {
	for _, spec := range sortedSpecs(Resources[typ]) {
		if err := spec.Delete(ctx, cl, c); err != nil && onError != nil {
			onError(spec.Label, spec.Name(c), err)
		}
	}
}

// cleanupStale removes the Lambda-only resources of a handler that is now
// resource-only (`.build()`).
func (r *run) cleanupStale(ctx context.Context, typ discover.HandlerType, handler string) {
	c := NameCtx{Project: r.in.Project, Stage: r.stage, Handler: handler}
	for _, spec := range sortedSpecs(Resources[typ]) {
		if !spec.RequiresHandler {
			continue
		}
		if err := spec.Delete(ctx, r.clients, c); err != nil {
			r.report.Log("[%s] %s: stale %s %s: %v", typ, handler, spec.Label, spec.Name(c), err)
		}
	}
}
