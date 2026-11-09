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
// derived (CloudFront distributions, SES identities), which are found by
// tag. Everything a deploy creates must be listed here, or cleanup misses it.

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
	// Shared resources belong to the stage, not one handler; skipped when
	// deleting a single handler.
	Shared bool
	// RequiresHandler marks resources that exist only with a Lambda: they
	// are removed when a handler switches to resource-only mode.
	RequiresHandler bool
}

const (
	orderECSService  = 10
	orderLambda      = 20
	orderScheduler   = 30
	orderSQS         = 40
	orderCloudFront  = 50
	orderSES         = 60
	orderDynamoDB    = 70
	orderS3          = 80
	orderECSTask     = 85
	orderLogs        = 90
	orderECSCluster  = 100
	orderLambdaLayer = 120
	orderIAMRole     = 130
)

func stdName(c NameCtx) string { return c.std() }
func suffixed(suffix string) func(NameCtx) string {
	return func(c NameCtx) string { return c.std() + suffix }
}
func byTag(NameCtx) string { return "(by tag)" }

func deleteLambda(ctx context.Context, cl *aws.Clients, c NameCtx) error {
	return cl.DeleteLambda(ctx, c.std(), false)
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
func deleteSESByTag(ctx context.Context, cl *aws.Clients, c NameCtx) error {
	arns, err := cl.FindHandlerResourceArns(ctx, c.Project, c.Stage, c.Handler, "arn:aws:ses:")
	if err != nil {
		return err
	}
	for _, arn := range arns {
		if err := cl.DeleteSesIdentity(ctx, arn[strings.LastIndex(arn, "/")+1:]); err != nil {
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
	discover.MCP: {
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
	discover.Mailer: {
		{Type: "ses", Label: "SES Identity", Order: orderSES, Name: byTag, Delete: deleteSESByTag},
	},
	discover.StaticSite: {
		{Type: "lambda", Label: "Lambda@Edge", Order: orderLambda, Name: suffixed("-middleware"), Delete: func(ctx context.Context, cl *aws.Clients, c NameCtx) error {
			return cl.DeleteLambda(ctx, c.std()+"-middleware", true)
		}},
		{Type: "cloudfront-distribution", Label: "CloudFront Distribution", Order: orderCloudFront, Name: byTag, Delete: deleteCloudFrontByTag},
		{Type: "s3-bucket", Label: "S3 Bucket", Order: orderS3, Name: func(c NameCtx) string { return strings.ToLower(c.std() + "-site") }, Delete: func(ctx context.Context, cl *aws.Clients, c NameCtx) error {
			return cl.DeleteBucket(ctx, strings.ToLower(c.std()+"-site"))
		}},
		{Type: "iam-role", Label: "Edge IAM Role", Order: orderIAMRole, Name: suffixed("-middleware-role"), Delete: deleteRole("-middleware-role")},
	},
	discover.App: {
		{Type: "lambda", Label: "Lambda", Order: orderLambda, Name: stdName, Delete: deleteLambda},
		{Type: "cloudfront-distribution", Label: "CloudFront Distribution", Order: orderCloudFront, Name: byTag, Delete: deleteCloudFrontByTag},
		{Type: "s3-bucket", Label: "S3 Bucket", Order: orderS3, Name: func(c NameCtx) string { return strings.ToLower(c.std() + "-assets") }, Delete: func(ctx context.Context, cl *aws.Clients, c NameCtx) error {
			return cl.DeleteBucket(ctx, strings.ToLower(c.std()+"-assets"))
		}},
		{Type: "iam-role", Label: "IAM Role", Order: orderIAMRole, Name: suffixed("-role"), Delete: deleteRole("-role")},
	},
	discover.Worker: {
		{Type: "ecs", Label: "ECS Service", Order: orderECSService, Name: stdName, Delete: func(ctx context.Context, cl *aws.Clients, c NameCtx) error {
			return cl.DeleteEcsService(ctx, c.Project+"-"+c.Stage, c.std())
		}},
		{Type: "sqs", Label: "SQS Queue", Order: orderSQS, Name: suffixed("-worker"), Delete: func(ctx context.Context, cl *aws.Clients, c NameCtx) error {
			return cl.DeleteStandardQueue(ctx, c.std()+"-worker")
		}},
		{Type: "ecs", Label: "ECS Task Definition", Order: orderECSTask, Name: stdName, Delete: func(ctx context.Context, cl *aws.Clients, c NameCtx) error {
			return cl.DeregisterTaskDefinitions(ctx, c.std())
		}},
		{Type: "logs", Label: "CloudWatch Logs", Order: orderLogs, Name: func(c NameCtx) string { return "/ecs/" + c.std() }, Delete: func(ctx context.Context, cl *aws.Clients, c NameCtx) error {
			return cl.DeleteLogGroup(ctx, "/ecs/"+c.std())
		}},
		{Type: "s3-bucket", Label: "S3 Bucket (code)", Order: orderS3, Name: func(c NameCtx) string { return c.Project + "-" + c.Stage + "-effortless" }, Delete: func(ctx context.Context, cl *aws.Clients, c NameCtx) error {
			return cl.DeleteBucket(ctx, c.Project+"-"+c.Stage+"-effortless")
		}, Shared: true},
		{Type: "ecs", Label: "ECS Cluster", Order: orderECSCluster, Name: func(c NameCtx) string { return c.Project + "-" + c.Stage }, Delete: func(ctx context.Context, cl *aws.Clients, c NameCtx) error {
			return cl.DeleteEcsCluster(ctx, c.Project+"-"+c.Stage)
		}, Shared: true},
		{Type: "iam-role", Label: "Task IAM Role", Order: orderIAMRole, Name: suffixed("-task-role"), Delete: deleteRole("-task-role")},
		{Type: "iam-role", Label: "Execution IAM Role", Order: orderIAMRole, Name: func(c NameCtx) string { return c.Project + "-" + c.Stage + "-ecs-execution-role" }, Delete: func(ctx context.Context, cl *aws.Clients, c NameCtx) error {
			return cl.DeleteRole(ctx, c.Project+"-"+c.Stage+"-ecs-execution-role")
		}, Shared: true},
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
func DeleteHandlerResources(ctx context.Context, cl *aws.Clients, typ discover.HandlerType, c NameCtx, skipShared bool, onError func(label, name string, err error)) {
	for _, spec := range sortedSpecs(Resources[typ]) {
		if skipShared && spec.Shared {
			continue
		}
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
