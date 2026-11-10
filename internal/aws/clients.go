// Package aws is the thin layer over aws-sdk-go-v2 the deploy uses: one
// ensure* function per resource (create when missing, update when changed,
// report whether anything happened), the matching delete, and the lookups
// status and cleanup need. Every function takes the Clients for the project's
// region; CloudFront and ACM live in us-east-1 and have their own clients.
package aws

import (
	"context"
	"log/slog"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/acm"
	"github.com/aws/aws-sdk-go-v2/service/cloudfront"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	"github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/scheduler"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
)

// GlobalRegion is where CloudFront and the ACM certificates for CloudFront
// live.
const GlobalRegion = "us-east-1"

// Clients holds one client per service, for the project's region and for
// the global region where that matters.
type Clients struct {
	Region string

	Lambda     *lambda.Client
	IAM        *iam.Client
	DynamoDB   *dynamodb.Client
	SQS        *sqs.Client
	S3         *s3.Client
	Scheduler  *scheduler.Client
	SSM        *ssm.Client
	Logs       *cloudwatchlogs.Client
	CloudWatch *cloudwatch.Client
	Tagging    *resourcegroupstaggingapi.Client

	// Global services, in us-east-1.
	CloudFront    *cloudfront.Client
	ACM           *acm.Client
	TaggingGlobal *resourcegroupstaggingapi.Client
}

// New loads the default credential chain and builds the clients.
func New(ctx context.Context, region string) (*Clients, error) {
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
	if err != nil {
		return nil, err
	}
	global := cfg.Copy()
	global.Region = GlobalRegion
	return &Clients{
		Region:        region,
		Lambda:        lambda.NewFromConfig(cfg),
		IAM:           iam.NewFromConfig(cfg),
		DynamoDB:      dynamodb.NewFromConfig(cfg),
		SQS:           sqs.NewFromConfig(cfg),
		S3:            s3.NewFromConfig(cfg),
		Scheduler:     scheduler.NewFromConfig(cfg),
		SSM:           ssm.NewFromConfig(cfg),
		Logs:          cloudwatchlogs.NewFromConfig(cfg),
		CloudWatch:    cloudwatch.NewFromConfig(cfg),
		Tagging:       resourcegroupstaggingapi.NewFromConfig(cfg),
		CloudFront:    cloudfront.NewFromConfig(global),
		ACM:           acm.NewFromConfig(global),
		TaggingGlobal: resourcegroupstaggingapi.NewFromConfig(global),
	}, nil
}

// debugf is the deploy's verbose log line.
func debugf(format string, args ...any) {
	slog.Debug(sprintf(format, args...))
}

func str(s string) *string { return aws.String(s) }
func i32(n int) *int32     { return aws.Int32(int32(n)) }
func i64(n int64) *int64   { return aws.Int64(n) }
func boolp(b bool) *bool   { return aws.Bool(b) }

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
