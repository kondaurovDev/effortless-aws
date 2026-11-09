package aws

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	ltypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"
)

// GSITagPK is the built-in index, tag (hash) + pk (range): queries across
// partitions by entity type.
const GSITagPK = "tag-pk-index"

// TableInput describes the single-table DynamoDB table every defineTable
// gets: pk/sk keys, the tag GSI, TTL on "ttl", and a stream when a handler
// consumes it.
type TableInput struct {
	Name        string
	BillingMode string
	// StreamView, when set, enables the stream with this view; empty
	// reconciles the stream to disabled.
	StreamView string
	Tags       Tags
}

// TableResult is the table's ARN, its stream's ARN when enabled, and
// whether the table was just created.
type TableResult struct {
	TableArn  string
	StreamArn string
	Created   bool
}

func ddbTags(tags Tags) []types.Tag {
	out := make([]types.Tag, 0, len(tags))
	for _, k := range tags.keys() {
		out = append(out, types.Tag{Key: str(k), Value: str(tags[k])})
	}
	return out
}

var tableAttributes = []types.AttributeDefinition{
	{AttributeName: str("pk"), AttributeType: types.ScalarAttributeTypeS},
	{AttributeName: str("sk"), AttributeType: types.ScalarAttributeTypeS},
	{AttributeName: str("tag"), AttributeType: types.ScalarAttributeTypeS},
}

var tagIndexKeySchema = []types.KeySchemaElement{
	{AttributeName: str("tag"), KeyType: types.KeyTypeHash},
	{AttributeName: str("pk"), KeyType: types.KeyTypeRange},
}

func streamSpec(view string) *types.StreamSpecification {
	return &types.StreamSpecification{StreamEnabled: boolp(true), StreamViewType: types.StreamViewType(view)}
}

func (c *Clients) waitForTableActive(ctx context.Context, name string) (*types.TableDescription, error) {
	var last string
	for i := 0; i < 15; i++ {
		out, err := c.DynamoDB.DescribeTable(ctx, &dynamodb.DescribeTableInput{TableName: str(name)})
		if err != nil {
			return nil, err
		}
		switch out.Table.TableStatus {
		case types.TableStatusActive:
			return out.Table, nil
		case types.TableStatusCreating, types.TableStatusUpdating:
			last = string(out.Table.TableStatus)
		default:
			return nil, fmt.Errorf("table %s is in unexpected state: %s", name, out.Table.TableStatus)
		}
		sleep(ctx, 2*time.Second)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return nil, fmt.Errorf("table %s did not become active (last status %s)", name, last)
}

func (c *Clients) ensureTimeToLive(ctx context.Context, name, attribute string) error {
	current, err := c.DynamoDB.DescribeTimeToLive(ctx, &dynamodb.DescribeTimeToLiveInput{TableName: str(name)})
	if err != nil {
		return err
	}
	if d := current.TimeToLiveDescription; d != nil {
		if d.TimeToLiveStatus == types.TimeToLiveStatusEnabled && deref(d.AttributeName) == attribute {
			return nil
		}
		if d.TimeToLiveStatus == types.TimeToLiveStatusEnabling {
			debugf("TTL is being enabled on %s, waiting...", name)
			sleep(ctx, 5*time.Second)
			return nil
		}
	}
	debugf("Enabling TTL on %s (attribute: %s)", name, attribute)
	_, err = c.DynamoDB.UpdateTimeToLive(ctx, &dynamodb.UpdateTimeToLiveInput{
		TableName:               str(name),
		TimeToLiveSpecification: &types.TimeToLiveSpecification{Enabled: boolp(true), AttributeName: str(attribute)},
	})
	return err
}

// EnsureTable creates the table or reconciles an existing one: tags, the
// stream's state and view, the tag GSI, TTL.
func (c *Clients) EnsureTable(ctx context.Context, in TableInput) (*TableResult, error) {
	billing := in.BillingMode
	if billing == "" {
		billing = "PAY_PER_REQUEST"
	}
	existing, err := c.DynamoDB.DescribeTable(ctx, &dynamodb.DescribeTableInput{TableName: str(in.Name)})
	if err != nil && !isNotFound(err) {
		return nil, err
	}
	result := &TableResult{Created: existing == nil}

	if existing == nil {
		debugf("Creating table %s...", in.Name)
		input := &dynamodb.CreateTableInput{
			TableName: str(in.Name),
			KeySchema: []types.KeySchemaElement{
				{AttributeName: str("pk"), KeyType: types.KeyTypeHash},
				{AttributeName: str("sk"), KeyType: types.KeyTypeRange},
			},
			AttributeDefinitions: tableAttributes,
			GlobalSecondaryIndexes: []types.GlobalSecondaryIndex{{
				IndexName: str(GSITagPK), KeySchema: tagIndexKeySchema,
				Projection: &types.Projection{ProjectionType: types.ProjectionTypeAll},
			}},
			BillingMode: types.BillingMode(billing),
		}
		if in.StreamView != "" {
			input.StreamSpecification = streamSpec(in.StreamView)
		}
		if len(in.Tags) > 0 {
			input.Tags = ddbTags(in.Tags)
		}
		if _, err := c.DynamoDB.CreateTable(ctx, input); err != nil {
			return nil, err
		}
		table, err := c.waitForTableActive(ctx, in.Name)
		if err != nil {
			return nil, err
		}
		result.TableArn = deref(table.TableArn)
		result.StreamArn = deref(table.LatestStreamArn)
	} else {
		table := existing.Table
		debugf("Table %s already exists", in.Name)
		if len(in.Tags) > 0 {
			if _, err := c.DynamoDB.TagResource(ctx, &dynamodb.TagResourceInput{ResourceArn: table.TableArn, Tags: ddbTags(in.Tags)}); err != nil {
				return nil, err
			}
		}
		desiredEnabled := in.StreamView != ""
		currentEnabled := table.StreamSpecification != nil && table.StreamSpecification.StreamEnabled != nil && *table.StreamSpecification.StreamEnabled
		currentView := ""
		if table.StreamSpecification != nil {
			currentView = string(table.StreamSpecification.StreamViewType)
		}
		disable := &types.StreamSpecification{StreamEnabled: boolp(false)}
		switch {
		case desiredEnabled && !currentEnabled:
			debugf("Enabling stream on table %s...", in.Name)
			if err := c.updateTableStream(ctx, in.Name, streamSpec(in.StreamView)); err != nil {
				return nil, err
			}
		case !desiredEnabled && currentEnabled:
			debugf("Disabling stream on table %s...", in.Name)
			if err := c.updateTableStream(ctx, in.Name, disable); err != nil {
				return nil, err
			}
		case desiredEnabled && currentEnabled && currentView != in.StreamView:
			// AWS changes a stream's view in two steps: off, then on again.
			debugf("Changing stream view on table %s: %s → %s...", in.Name, currentView, in.StreamView)
			if err := c.updateTableStream(ctx, in.Name, disable); err != nil {
				return nil, err
			}
			if err := c.updateTableStream(ctx, in.Name, streamSpec(in.StreamView)); err != nil {
				return nil, err
			}
		}
		hasGSI := false
		for _, gsi := range table.GlobalSecondaryIndexes {
			if deref(gsi.IndexName) == GSITagPK {
				hasGSI = true
			}
		}
		if !hasGSI {
			debugf("Adding GSI %s to table %s...", GSITagPK, in.Name)
			if _, err := c.DynamoDB.UpdateTable(ctx, &dynamodb.UpdateTableInput{
				TableName:            str(in.Name),
				AttributeDefinitions: tableAttributes,
				GlobalSecondaryIndexUpdates: []types.GlobalSecondaryIndexUpdate{{Create: &types.CreateGlobalSecondaryIndexAction{
					IndexName: str(GSITagPK), KeySchema: tagIndexKeySchema,
					Projection: &types.Projection{ProjectionType: types.ProjectionTypeAll},
				}}},
			}); err != nil {
				return nil, err
			}
			if _, err := c.waitForTableActive(ctx, in.Name); err != nil {
				return nil, err
			}
		}
		updated, err := c.DynamoDB.DescribeTable(ctx, &dynamodb.DescribeTableInput{TableName: str(in.Name)})
		if err != nil {
			return nil, err
		}
		result.TableArn = deref(updated.Table.TableArn)
		result.StreamArn = deref(updated.Table.LatestStreamArn)
	}

	if err := c.ensureTimeToLive(ctx, in.Name, "ttl"); err != nil {
		return nil, err
	}
	return result, nil
}

func (c *Clients) updateTableStream(ctx context.Context, name string, spec *types.StreamSpecification) error {
	if _, err := c.DynamoDB.UpdateTable(ctx, &dynamodb.UpdateTableInput{TableName: str(name), StreamSpecification: spec}); err != nil {
		return err
	}
	_, err := c.waitForTableActive(ctx, name)
	return err
}

// StreamMappingInput wires a table stream to a function.
type StreamMappingInput struct {
	FunctionArn string
	StreamArn   string
	BatchSize   int
	// BatchWindow in seconds; negative means unset.
	BatchWindow      int
	StartingPosition string
	OnFailureArn     string
	MaxRetries       int
}

// EnsureStreamMapping creates or updates the event source mapping, first
// dropping mappings to earlier streams of the same table (a stream that was
// disabled and re-enabled gets a new ARN).
func (c *Clients) EnsureStreamMapping(ctx context.Context, in StreamMappingInput) error {
	batchSize := in.BatchSize
	if batchSize == 0 {
		batchSize = 100
	}
	position := in.StartingPosition
	if position == "" {
		position = "LATEST"
	}
	destination := &ltypes.DestinationConfig{OnFailure: &ltypes.OnFailure{Destination: str(in.OnFailureArn)}}
	responseTypes := []ltypes.FunctionResponseType{ltypes.FunctionResponseTypeReportBatchItemFailures}

	tablePrefix := in.StreamArn
	if i := strings.Index(in.StreamArn, "/stream/"); i != -1 {
		tablePrefix = in.StreamArn[:i]
	}
	all, err := c.Lambda.ListEventSourceMappings(ctx, &lambda.ListEventSourceMappingsInput{FunctionName: str(in.FunctionArn)})
	if err != nil {
		return err
	}
	for _, m := range all.EventSourceMappings {
		arn := deref(m.EventSourceArn)
		if arn != "" && strings.HasPrefix(arn, tablePrefix+"/stream/") && arn != in.StreamArn {
			debugf("Removing stale event source mapping %s (previous stream of same table)", deref(m.UUID))
			_, _ = c.Lambda.DeleteEventSourceMapping(ctx, &lambda.DeleteEventSourceMappingInput{UUID: m.UUID})
		}
	}

	existing, err := c.Lambda.ListEventSourceMappings(ctx, &lambda.ListEventSourceMappingsInput{FunctionName: str(in.FunctionArn), EventSourceArn: str(in.StreamArn)})
	if err != nil {
		return err
	}
	var window *int32
	if in.BatchWindow >= 0 {
		window = i32(in.BatchWindow)
	}
	if len(existing.EventSourceMappings) > 0 {
		debugf("Updating event source mapping...")
		_, err := c.Lambda.UpdateEventSourceMapping(ctx, &lambda.UpdateEventSourceMappingInput{
			UUID: existing.EventSourceMappings[0].UUID, FunctionName: str(in.FunctionArn), BatchSize: i32(batchSize),
			MaximumBatchingWindowInSeconds: window, FunctionResponseTypes: responseTypes, BisectBatchOnFunctionError: boolp(true),
			MaximumRetryAttempts: i32(in.MaxRetries), DestinationConfig: destination, Enabled: boolp(true),
		})
		return err
	}
	debugf("Creating event source mapping...")
	_, err = c.Lambda.CreateEventSourceMapping(ctx, &lambda.CreateEventSourceMappingInput{
		FunctionName: str(in.FunctionArn), EventSourceArn: str(in.StreamArn), BatchSize: i32(batchSize),
		MaximumBatchingWindowInSeconds: window, StartingPosition: ltypes.EventSourcePosition(position),
		FunctionResponseTypes: responseTypes, BisectBatchOnFunctionError: boolp(true),
		MaximumRetryAttempts: i32(in.MaxRetries), DestinationConfig: destination, Enabled: boolp(true),
	})
	return err
}

// DeleteTable deletes the table; a missing one is fine.
func (c *Clients) DeleteTable(ctx context.Context, name string) error {
	debugf("Deleting DynamoDB table: %s", name)
	_, err := c.DynamoDB.DeleteTable(ctx, &dynamodb.DeleteTableInput{TableName: str(name)})
	if err != nil && isNotFound(err) {
		return nil
	}
	return err
}

// DescribeTable is the table's description, or nil when absent.
func (c *Clients) DescribeTable(ctx context.Context, name string) (*types.TableDescription, error) {
	out, err := c.DynamoDB.DescribeTable(ctx, &dynamodb.DescribeTableInput{TableName: str(name)})
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return out.Table, nil
}
