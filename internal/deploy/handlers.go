package deploy

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	ltypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"

	"github.com/kondaurovDev/effortless-aws/internal/aws"
	"github.com/kondaurovDev/effortless-aws/internal/build"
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
	// Site/app extras.
	DistributionDomain string
	DistributionID     string
	SEOGenerated       []string
	Indexing           *IndexingResult
	// Mailer extras.
	Domain      string
	Verified    bool
	DKIMRecords []aws.DKIMRecord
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

// ============ api / mcp ============

func (r *run) deployAPI(ctx context.Context, h discover.Handler) (*HandlerResult, error) {
	env := r.env(h)
	if h.Type == discover.API && r.cfSigning != nil {
		env.Env["EFF_CF_SIGNING_KEY"] = r.cfSigning.KeySSMPath
		env.Env["EFF_CF_KEY_PAIR_ID"] = r.cfSigning.PublicKeyID
		domain := r.cfDomain
		if domain == "" {
			domain = "*"
		}
		env.Env["EFF_CF_DOMAIN"] = domain
		env.add(ssmPermissions...)
	}
	if h.Type == discover.MCP && !h.Config.HasHandler {
		r.report.Warn("MCP handler %q has no tools, resources, or prompts registered. The server will respond to protocol messages but expose nothing.", h.ExportName)
	}
	fn, err := r.deployCoreLambda(ctx, coreLambdaInput{Handler: h, Env: env})
	if err != nil {
		return nil, err
	}
	lambdaName := r.name(h.ExportName)
	invokeMode := ltypes.InvokeModeBuffered
	if h.Type == discover.API && Config(h.Config.Config).Bool("stream", false) {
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

// ============ mailer ============

func (r *run) deployMailer(ctx context.Context, h discover.Handler) (*HandlerResult, error) {
	domain := Config(h.Config.Config).String("domain")
	identity, err := r.clients.EnsureSesIdentity(ctx, domain, r.tags(h.ExportName))
	if err != nil {
		return nil, fmt.Errorf("%s: ses identity: %w", h.ExportName, err)
	}
	status := aws.Created
	if identity.Verified {
		status = aws.Unchanged
	}
	return &HandlerResult{ExportName: h.ExportName, Type: h.Type, Status: status, Domain: identity.Domain, Verified: identity.Verified, DKIMRecords: identity.DKIMRecords}, nil
}

// ============ worker ============

const workerImage = "kondaurov/effortless-aws-runner:latest"

var fargateSizes = map[string][2]int{
	"0.25vCPU-512mb": {256, 512}, "0.5vCPU-1gb": {512, 1024}, "1vCPU-2gb": {1024, 2048}, "2vCPU-4gb": {2048, 4096}, "4vCPU-8gb": {4096, 8192},
}

func (r *run) deployWorker(ctx context.Context, h discover.Handler) (*HandlerResult, error) {
	cfg := Config(h.Config.Config)
	env := r.env(h)
	tags := r.tags(h.ExportName)
	clusterName := r.in.Project + "-" + r.stage
	serviceName := r.name(h.ExportName)
	queueName := serviceName + "-worker"
	logGroup := "/ecs/" + serviceName
	bucket := r.in.Project + "-" + r.stage + "-effortless"
	key := fmt.Sprintf("effortless/%s/%s/%s/worker.zip", r.in.Project, r.stage, h.ExportName)
	sizeName := cfg.String("size")
	if sizeName == "" {
		sizeName = "0.5vCPU-1gb"
	}
	size, ok := fargateSizes[sizeName]
	if !ok {
		return nil, fmt.Errorf("%s: invalid Fargate size %q", h.ExportName, sizeName)
	}
	idle, err := cfg.Seconds("idleTimeout", 300)
	if err != nil {
		return nil, fmt.Errorf("%s: idleTimeout: %w", h.ExportName, err)
	}

	queue, err := r.clients.EnsureStandardQueueWith(ctx, queueName, map[string]string{"VisibilityTimeout": "60", "MessageRetentionPeriod": "345600"}, tags)
	if err != nil {
		return nil, fmt.Errorf("%s: queue: %w", h.ExportName, err)
	}
	runtimeDir, err := build.ResolveRuntimeDir(r.absFile(h.File))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", h.ExportName, err)
	}
	bundled, err := build.Bundle(build.BundleInput{ProjectDir: r.in.ProjectDir, File: h.File, ExportName: h.ExportName, Type: discover.Worker, RuntimeDir: runtimeDir})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", h.ExportName, err)
	}
	var static []build.StaticFile
	if len(h.Config.StaticGlobs) > 0 {
		resolved, err := build.ResolveStaticFiles(h.Config.StaticGlobs, r.in.ProjectDir)
		if err != nil {
			return nil, err
		}
		static = resolved.Files
	}
	zipped, err := build.Zip(bundled.Code, "", static)
	if err != nil {
		return nil, err
	}
	if err := r.clients.EnsurePrivateBucket(ctx, bucket, r.in.Region); err != nil {
		return nil, fmt.Errorf("%s: code bucket: %w", h.ExportName, err)
	}
	if err := r.clients.PutObjectRaw(ctx, bucket, key, zipped); err != nil {
		return nil, fmt.Errorf("%s: upload: %w", h.ExportName, err)
	}
	if err := r.clients.EnsureLogGroup(ctx, logGroup); err != nil {
		return nil, err
	}
	if _, err := r.clients.EnsureCluster(ctx, clusterName, tags); err != nil {
		return nil, fmt.Errorf("%s: cluster: %w", h.ExportName, err)
	}
	taskPermissions := append([]string{
		"sqs:ReceiveMessage", "sqs:DeleteMessage", "sqs:GetQueueAttributes",
		"ecs:UpdateService", "ecs:DescribeServices", "s3:GetObject", "logs:CreateLogStream", "logs:PutLogEvents",
	}, env.Permissions...)
	taskRoleArn, err := r.clients.EnsureEcsTaskRole(ctx, r.in.Project, r.stage, h.ExportName, taskPermissions, tags)
	if err != nil {
		return nil, err
	}
	executionRoleArn, err := r.clients.EnsureEcsExecutionRole(ctx, r.in.Project, r.stage, tags)
	if err != nil {
		return nil, err
	}
	environment := map[string]string{
		"EFF_CODE_URL": "s3://" + bucket + "/" + key, "EFF_WORKER_QUEUE_URL": queue.URL, "EFF_IDLE_TIMEOUT": fmt.Sprint(idle),
		"EFF_CLUSTER": clusterName, "EFF_SERVICE": serviceName,
	}
	for k, v := range env.Env {
		environment[k] = v
	}
	taskDefinitionArn, err := r.clients.EnsureTaskDefinition(ctx, aws.TaskDefinitionInput{
		Family: serviceName, ContainerName: h.ExportName, Image: workerImage, Memory: size[1], CPU: size[0], Environment: environment,
		TaskRoleArn: taskRoleArn, ExecutionRoleArn: executionRoleArn, LogGroup: logGroup, Region: r.in.Region, Tags: tags,
	})
	if err != nil {
		return nil, fmt.Errorf("%s: task definition: %w", h.ExportName, err)
	}
	subnets, err := r.clients.DefaultVpcSubnets(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := r.clients.EnsureService(ctx, aws.ServiceInput{Cluster: clusterName, ServiceName: serviceName, TaskDefinitionArn: taskDefinitionArn, Subnets: subnets, AssignPublicIP: true, Tags: tags}); err != nil {
		return nil, fmt.Errorf("%s: service: %w", h.ExportName, err)
	}
	r.report.Bundle(h.ExportName, bundled.Code)
	return &HandlerResult{ExportName: h.ExportName, Type: h.Type, Status: aws.Created, BundleSize: len(zipped), QueueURL: queue.URL}, nil
}
