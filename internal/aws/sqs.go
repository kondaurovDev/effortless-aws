package aws

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/lambda"
	ltypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
)

// Queue is a queue's URL and ARN.
type Queue struct {
	URL string
	Arn string
}

// ensureQueue creates the queue with the attributes, or sets them on the
// existing one, and returns its URL and ARN.
func (c *Clients) ensureQueue(ctx context.Context, name string, attributes map[string]string, tags Tags) (*Queue, error) {
	url, err := c.queueURL(ctx, name)
	if err != nil {
		return nil, err
	}
	if url == "" {
		debugf("Creating queue %s...", name)
		out, err := c.SQS.CreateQueue(ctx, &sqs.CreateQueueInput{QueueName: str(name), Attributes: attributes, Tags: tags})
		if err != nil {
			return nil, err
		}
		url = deref(out.QueueUrl)
	} else {
		debugf("Queue %s already exists", name)
		if len(attributes) > 0 {
			if _, err := c.SQS.SetQueueAttributes(ctx, &sqs.SetQueueAttributesInput{QueueUrl: str(url), Attributes: attributes}); err != nil {
				return nil, err
			}
		}
		if len(tags) > 0 {
			if _, err := c.SQS.TagQueue(ctx, &sqs.TagQueueInput{QueueUrl: str(url), Tags: tags}); err != nil {
				return nil, err
			}
		}
	}
	attrs, err := c.SQS.GetQueueAttributes(ctx, &sqs.GetQueueAttributesInput{QueueUrl: str(url), AttributeNames: []types.QueueAttributeName{types.QueueAttributeNameQueueArn}})
	if err != nil {
		return nil, err
	}
	arn := attrs.Attributes["QueueArn"]
	if arn == "" {
		return nil, fmt.Errorf("could not resolve ARN for queue %s", name)
	}
	return &Queue{URL: url, Arn: arn}, nil
}

// queueURL is the queue's URL, or "" when it does not exist.
func (c *Clients) queueURL(ctx context.Context, name string) (string, error) {
	out, err := c.SQS.GetQueueUrl(ctx, &sqs.GetQueueUrlInput{QueueName: str(name)})
	if err != nil {
		if isNotFound(err) {
			return "", nil
		}
		return "", err
	}
	return deref(out.QueueUrl), nil
}

// FifoQueueInput describes a defineQueue's FIFO queue and its dead-letter
// queue. Zero durations take the defaults.
type FifoQueueInput struct {
	Name                      string
	VisibilityTimeout         int
	RetentionPeriod           int
	Delay                     int
	ContentBasedDeduplication bool
	MaxReceiveCount           int
	Tags                      Tags
}

// FifoQueueResult is the main queue and its DLQ.
type FifoQueueResult struct {
	Queue Queue
	DLQ   Queue
}

// EnsureFifoQueue creates the DLQ first (the redrive policy needs its ARN),
// then the main queue.
func (c *Clients) EnsureFifoQueue(ctx context.Context, in FifoQueueInput) (*FifoQueueResult, error) {
	visibility := in.VisibilityTimeout
	if visibility == 0 {
		visibility = 30
	}
	retention := in.RetentionPeriod
	if retention == 0 {
		retention = 345600
	}
	maxReceive := in.MaxReceiveCount
	if maxReceive == 0 {
		maxReceive = 3
	}
	dedupe := strconv.FormatBool(in.ContentBasedDeduplication)

	dlq, err := c.ensureQueue(ctx, in.Name+"-dlq.fifo", map[string]string{
		"FifoQueue": "true", "ContentBasedDeduplication": dedupe, "MessageRetentionPeriod": strconv.Itoa(retention),
	}, in.Tags)
	if err != nil {
		return nil, err
	}
	redrive, _ := json.Marshal(map[string]any{"deadLetterTargetArn": dlq.Arn, "maxReceiveCount": maxReceive})
	queue, err := c.ensureQueue(ctx, in.Name+".fifo", map[string]string{
		"FifoQueue": "true", "ContentBasedDeduplication": dedupe, "VisibilityTimeout": strconv.Itoa(visibility),
		"MessageRetentionPeriod": strconv.Itoa(retention), "DelaySeconds": strconv.Itoa(in.Delay), "RedrivePolicy": string(redrive),
	}, in.Tags)
	if err != nil {
		return nil, err
	}
	return &FifoQueueResult{Queue: *queue, DLQ: *dlq}, nil
}

// EnsureStandardQueue is a plain queue with default attributes.
func (c *Clients) EnsureStandardQueue(ctx context.Context, name string, tags Tags) (*Queue, error) {
	return c.ensureQueue(ctx, name, map[string]string{}, tags)
}

// EnsureStandardQueueWith is a plain queue with attributes (a worker's
// queue).
func (c *Clients) EnsureStandardQueueWith(ctx context.Context, name string, attributes map[string]string, tags Tags) (*Queue, error) {
	return c.ensureQueue(ctx, name, attributes, tags)
}

// QueueMessageCount is the approximate number of messages, or -1 when the
// queue does not exist.
func (c *Clients) QueueMessageCount(ctx context.Context, name string) (int, error) {
	url, err := c.queueURL(ctx, name)
	if err != nil {
		return 0, err
	}
	if url == "" {
		return -1, nil
	}
	attrs, err := c.SQS.GetQueueAttributes(ctx, &sqs.GetQueueAttributesInput{QueueUrl: str(url), AttributeNames: []types.QueueAttributeName{types.QueueAttributeNameApproximateNumberOfMessages}})
	if err != nil {
		return 0, err
	}
	n, _ := strconv.Atoi(attrs.Attributes["ApproximateNumberOfMessages"])
	return n, nil
}

// EnsureSqsMapping wires a queue to a function. BatchWindow < 0 means unset.
func (c *Clients) EnsureSqsMapping(ctx context.Context, functionArn, queueArn string, batchSize, batchWindow int) error {
	if batchSize == 0 {
		batchSize = 10
	}
	var window *int32
	if batchWindow >= 0 {
		window = i32(batchWindow)
	}
	responseTypes := []ltypes.FunctionResponseType{ltypes.FunctionResponseTypeReportBatchItemFailures}
	existing, err := c.Lambda.ListEventSourceMappings(ctx, &lambda.ListEventSourceMappingsInput{FunctionName: str(functionArn), EventSourceArn: str(queueArn)})
	if err != nil {
		return err
	}
	if len(existing.EventSourceMappings) > 0 {
		debugf("Updating SQS event source mapping...")
		_, err := c.Lambda.UpdateEventSourceMapping(ctx, &lambda.UpdateEventSourceMappingInput{
			UUID: existing.EventSourceMappings[0].UUID, FunctionName: str(functionArn), BatchSize: i32(batchSize),
			MaximumBatchingWindowInSeconds: window, FunctionResponseTypes: responseTypes, Enabled: boolp(true),
		})
		return err
	}
	debugf("Creating SQS event source mapping...")
	_, err = c.Lambda.CreateEventSourceMapping(ctx, &lambda.CreateEventSourceMappingInput{
		FunctionName: str(functionArn), EventSourceArn: str(queueArn), BatchSize: i32(batchSize),
		MaximumBatchingWindowInSeconds: window, FunctionResponseTypes: responseTypes, Enabled: boolp(true),
	})
	return err
}

func (c *Clients) deleteQueue(ctx context.Context, name string) error {
	debugf("Deleting SQS queue: %s", name)
	url, err := c.queueURL(ctx, name)
	if err != nil || url == "" {
		return err
	}
	_, err = c.SQS.DeleteQueue(ctx, &sqs.DeleteQueueInput{QueueUrl: str(url)})
	return err
}

// DeleteStandardQueue deletes a plain queue; missing is fine.
func (c *Clients) DeleteStandardQueue(ctx context.Context, name string) error {
	return c.deleteQueue(ctx, name)
}

// DeleteFifoQueue deletes a defineQueue's main queue and then its DLQ.
func (c *Clients) DeleteFifoQueue(ctx context.Context, name string) error {
	base := strings.TrimSuffix(name, ".fifo")
	if err := c.deleteQueue(ctx, base+".fifo"); err != nil {
		return err
	}
	return c.deleteQueue(ctx, base+"-dlq.fifo")
}
