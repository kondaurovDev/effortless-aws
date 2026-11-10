package deploy

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	ltypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"

	"github.com/kondaurovDev/effortless-aws/internal/aws"
	"github.com/kondaurovDev/effortless-aws/internal/discover"
)

// HandlerResult is what one handler's deploy produced; the manifest and
// the summary read it.
type HandlerResult struct {
	ExportName  string
	Type        discover.HandlerType
	Status      aws.Status
	BundleSize  int
	FunctionArn string
	URL         string
	TableArn    string
	QueueURL    string
	BucketName  string
	Schedule    string
	Timezone    string
	// Site extras.
	DistributionDomain string
	DistributionID     string
	SEOGenerated       []string
}

var (
	tablePermissions  = []string{"dynamodb:*", "logs:*", "sqs:SendMessage"}
	queuePermissions  = []string{"sqs:*", "logs:*"}
	bucketPermissions = []string{"s3:*", "logs:*"}
	cronPermissions   = []string{"logs:*"}
)

func (r *run) env(h discover.Handler) *handlerEnv {
	return resolveEnv(h.Config.DepsKeys, h.Config.SecretEntries, r.resources, r.in.Project, r.stage)
}

// ============ table ============

func (r *run) deployTable(ctx context.Context, h discover.Handler) (*HandlerResult, error) {
	cfg := Config(h.Config.Config)
	stream := cfg.Map("stream")
	tableName := r.name(h.ExportName)
	streamView := ""
	if h.Config.HasHandler {
		streamView = "NEW_AND_OLD_IMAGES"
		if v := stream.String("streamView"); v != "" {
			streamView = v
		}
	}
	table, err := r.clients.EnsureTable(ctx, aws.TableInput{Name: tableName, BillingMode: cfg.String("billingMode"), StreamView: streamView, Tags: r.tags(h.ExportName)})
	if err != nil {
		return nil, fmt.Errorf("%s: table: %w", h.ExportName, err)
	}
	result := &HandlerResult{ExportName: h.ExportName, Type: h.Type, TableArn: table.TableArn}
	if !h.Config.HasHandler {
		r.cleanupStale(ctx, discover.Table, h.ExportName)
		result.Status = aws.Unchanged
		if table.Created {
			result.Status = aws.Created
		}
		return result, nil
	}
	fn, err := r.deployCoreLambda(ctx, coreLambdaInput{Handler: h, DefaultPermissions: tablePermissions, Env: r.env(h), ExtraEnv: map[string]string{"EFF_DEP_SELF": "table:" + tableName}})
	if err != nil {
		return nil, err
	}
	dlq, err := r.clients.EnsureStandardQueue(ctx, tableName+"-dlq", r.tags(h.ExportName))
	if err != nil {
		return nil, fmt.Errorf("%s: dlq: %w", h.ExportName, err)
	}
	if table.StreamArn == "" {
		return nil, fmt.Errorf("table %s has a handler but no stream ARN", tableName)
	}
	batchWindow, err := stream.Seconds("batchWindow", 2)
	if err != nil {
		return nil, fmt.Errorf("%s: stream.batchWindow: %w", h.ExportName, err)
	}
	maxRetries := stream.Int("maxRetries", 1)
	if err := r.clients.EnsureStreamMapping(ctx, aws.StreamMappingInput{
		FunctionArn: fn.FunctionArn, StreamArn: table.StreamArn, BatchSize: stream.Int("batchSize", 100), BatchWindow: batchWindow,
		StartingPosition: stream.String("startingPosition"), OnFailureArn: dlq.Arn, MaxRetries: maxRetries,
	}); err != nil {
		return nil, fmt.Errorf("%s: stream mapping: %w", h.ExportName, err)
	}
	result.FunctionArn, result.Status, result.BundleSize = fn.FunctionArn, fn.Status, fn.BundleSize
	return result, nil
}

// ============ api ============

func (r *run) deployAPI(ctx context.Context, h discover.Handler) (*HandlerResult, error) {
	env := r.env(h)
	if r.cfSigning != nil {
		env.Env["EFF_CF_SIGNING_KEY"] = r.cfSigning.KeySSMPath
		env.Env["EFF_CF_KEY_PAIR_ID"] = r.cfSigning.PublicKeyID
		domain := r.cfDomain
		if domain == "" {
			domain = "*"
		}
		env.Env["EFF_CF_DOMAIN"] = domain
		env.add(ssmPermissions...)
	}
	fn, err := r.deployCoreLambda(ctx, coreLambdaInput{Handler: h, Env: env})
	if err != nil {
		return nil, err
	}
	lambdaName := r.name(h.ExportName)
	invokeMode := ltypes.InvokeModeBuffered
	if Config(h.Config.Config).Bool("stream", false) {
		invokeMode = ltypes.InvokeModeResponseStream
	}
	url, err := r.clients.EnsureFunctionURL(ctx, lambdaName, invokeMode)
	if err != nil {
		return nil, fmt.Errorf("%s: function url: %w", h.ExportName, err)
	}
	if err := r.clients.AddFunctionURLPublicAccess(ctx, lambdaName); err != nil {
		return nil, fmt.Errorf("%s: function url access: %w", h.ExportName, err)
	}
	return &HandlerResult{ExportName: h.ExportName, Type: h.Type, Status: fn.Status, BundleSize: fn.BundleSize, FunctionArn: fn.FunctionArn, URL: url}, nil
}

// ============ cron ============

func (r *run) deployCron(ctx context.Context, h discover.Handler) (*HandlerResult, error) {
	cfg := Config(h.Config.Config)
	fn, err := r.deployCoreLambda(ctx, coreLambdaInput{Handler: h, DefaultPermissions: cronPermissions, Env: r.env(h)})
	if err != nil {
		return nil, err
	}
	roleArn, err := r.clients.EnsureSchedulerRole(ctx, r.in.Project, r.stage, h.ExportName, fn.FunctionArn, r.tags(h.ExportName))
	if err != nil {
		return nil, fmt.Errorf("%s: scheduler role: %w", h.ExportName, err)
	}
	schedule := cfg.String("schedule")
	if _, err := r.clients.EnsureSchedule(ctx, aws.ScheduleInput{
		Name: r.name(h.ExportName), Expression: schedule, TargetArn: fn.FunctionArn, RoleArn: roleArn, Timezone: cfg.String("timezone"), Tags: r.tags(h.ExportName),
	}); err != nil {
		return nil, fmt.Errorf("%s: schedule: %w", h.ExportName, err)
	}
	return &HandlerResult{ExportName: h.ExportName, Type: h.Type, Status: fn.Status, BundleSize: fn.BundleSize, FunctionArn: fn.FunctionArn, Schedule: schedule, Timezone: cfg.String("timezone")}, nil
}

// ============ queue ============

func (r *run) deployQueue(ctx context.Context, h discover.Handler) (*HandlerResult, error) {
	cfg := Config(h.Config.Config)
	options, err := cfg.Lambda()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", h.ExportName, err)
	}
	timeout := options.Timeout
	if timeout == 0 {
		timeout = 30
	}
	visibility, err := cfg.Seconds("visibilityTimeout", timeout)
	if err != nil {
		return nil, fmt.Errorf("%s: visibilityTimeout: %w", h.ExportName, err)
	}
	if visibility < timeout {
		visibility = timeout
	}
	retention, err := cfg.Seconds("retentionPeriod", 0)
	if err != nil {
		return nil, fmt.Errorf("%s: retentionPeriod: %w", h.ExportName, err)
	}
	delay, err := cfg.Seconds("delay", 0)
	if err != nil {
		return nil, fmt.Errorf("%s: delay: %w", h.ExportName, err)
	}
	queueName := r.name(h.ExportName)
	queues, err := r.clients.EnsureFifoQueue(ctx, aws.FifoQueueInput{
		Name: queueName, VisibilityTimeout: visibility, RetentionPeriod: retention, Delay: delay,
		ContentBasedDeduplication: cfg.Bool("contentBasedDeduplication", true), MaxReceiveCount: cfg.Int("maxReceiveCount", 0), Tags: r.tags(h.ExportName),
	})
	if err != nil {
		return nil, fmt.Errorf("%s: queue: %w", h.ExportName, err)
	}
	result := &HandlerResult{ExportName: h.ExportName, Type: h.Type, QueueURL: queues.Queue.URL}
	if !h.Config.HasHandler {
		r.cleanupStale(ctx, discover.Queue, h.ExportName)
		result.Status = aws.Unchanged
		return result, nil
	}
	fn, err := r.deployCoreLambda(ctx, coreLambdaInput{Handler: h, DefaultPermissions: queuePermissions, Env: r.env(h), ExtraEnv: map[string]string{"EFF_QUEUE_URL": queues.Queue.URL, "EFF_QUEUE_ARN": queues.Queue.Arn}})
	if err != nil {
		return nil, err
	}
	poller := cfg.Map("poller")
	batchWindow, err := poller.Seconds("batchWindow", -1)
	if err != nil {
		return nil, fmt.Errorf("%s: poller.batchWindow: %w", h.ExportName, err)
	}
	if err := r.clients.EnsureSqsMapping(ctx, fn.FunctionArn, queues.Queue.Arn, poller.Int("batchSize", 10), batchWindow); err != nil {
		return nil, fmt.Errorf("%s: queue mapping: %w", h.ExportName, err)
	}
	result.FunctionArn, result.Status, result.BundleSize = fn.FunctionArn, fn.Status, fn.BundleSize
	return result, nil
}

// ============ bucket ============

func (r *run) deployBucket(ctx context.Context, h discover.Handler) (*HandlerResult, error) {
	cfg := Config(h.Config.Config)
	bucketName := strings.ToLower(r.name(h.ExportName))
	bucket, err := r.clients.EnsureBucket(ctx, bucketName, r.in.Region, r.tags(h.ExportName))
	if err != nil {
		return nil, fmt.Errorf("%s: bucket: %w", h.ExportName, err)
	}
	handlerDir := filepath.Dir(r.absFile(h.File))
	if seed := cfg.String("seed"); seed != "" {
		if _, err := r.clients.SeedFiles(ctx, bucketName, filepath.Join(handlerDir, seed)); err != nil {
			return nil, fmt.Errorf("%s: seed: %w", h.ExportName, err)
		}
	}
	if sync := cfg.String("sync"); sync != "" {
		if _, err := r.clients.SyncFiles(ctx, bucketName, filepath.Join(handlerDir, sync)); err != nil {
			return nil, fmt.Errorf("%s: sync: %w", h.ExportName, err)
		}
	}
	result := &HandlerResult{ExportName: h.ExportName, Type: h.Type, BucketName: bucketName}
	if !h.Config.HasHandler {
		if err := r.clients.ClearBucketNotification(ctx, bucketName); err != nil {
			return nil, fmt.Errorf("%s: notifications: %w", h.ExportName, err)
		}
		r.cleanupStale(ctx, discover.Bucket, h.ExportName)
		result.Status = aws.Unchanged
		if bucket.Created {
			result.Status = aws.Created
		}
		return result, nil
	}
	fn, err := r.deployCoreLambda(ctx, coreLambdaInput{Handler: h, DefaultPermissions: bucketPermissions, Env: r.env(h), ExtraEnv: map[string]string{"EFF_DEP_SELF": "bucket:" + bucketName}})
	if err != nil {
		return nil, err
	}
	if err := r.clients.AddS3LambdaPermission(ctx, fn.FunctionArn, bucketName); err != nil {
		return nil, fmt.Errorf("%s: s3 permission: %w", h.ExportName, err)
	}
	if err := r.clients.EnsureBucketNotification(ctx, bucketName, fn.FunctionArn, []string{"s3:ObjectCreated:*", "s3:ObjectRemoved:*"}, cfg.String("prefix"), cfg.String("suffix")); err != nil {
		return nil, fmt.Errorf("%s: notifications: %w", h.ExportName, err)
	}
	result.FunctionArn, result.Status, result.BundleSize = fn.FunctionArn, fn.Status, fn.BundleSize
	return result, nil
}
