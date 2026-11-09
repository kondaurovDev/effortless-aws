package aws

import (
	"context"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/cloudfront"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	cwtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	logtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
)

// LogEvent is one CloudWatch Logs event.
type LogEvent struct {
	// Timestamp in Unix milliseconds.
	Timestamp int64
	Message   string
}

// FilterLogEvents reads a log group's events since startMs across streams.
// A missing log group gives no events.
func (c *Clients) FilterLogEvents(ctx context.Context, logGroup string, startMs int64) ([]LogEvent, error) {
	var events []LogEvent
	var token *string
	for {
		page, err := c.Logs.FilterLogEvents(ctx, &cloudwatchlogs.FilterLogEventsInput{
			LogGroupName: str(logGroup), StartTime: i64(startMs), Interleaved: boolp(true), NextToken: token,
		})
		if err != nil {
			if isNotFound(err) {
				return events, nil
			}
			return nil, err
		}
		for _, e := range page.Events {
			ts := int64(0)
			if e.Timestamp != nil {
				ts = *e.Timestamp
			}
			events = append(events, LogEvent{Timestamp: ts, Message: deref(e.Message)})
		}
		if page.NextToken == nil || len(page.Events) == 0 {
			return events, nil
		}
		token = page.NextToken
	}
}

// MetricQuery is one CloudWatch metric statistic to fetch.
type MetricQuery struct {
	ID         string
	MetricName string
	Stat       string
}

// LambdaMetrics reads Lambda metrics for a function over a window, one
// value series per query ID.
func (c *Clients) LambdaMetrics(ctx context.Context, functionName string, start, end time.Time, queries []MetricQuery) (map[string][]float64, error) {
	seconds := int(end.Sub(start).Seconds())
	if seconds < 60 {
		seconds = 60
	}
	if seconds > 86400 {
		seconds = 86400
	}
	var dataQueries []cwtypes.MetricDataQuery
	for _, q := range queries {
		dataQueries = append(dataQueries, cwtypes.MetricDataQuery{
			Id: str(q.ID),
			MetricStat: &cwtypes.MetricStat{
				Metric: &cwtypes.Metric{Namespace: str("AWS/Lambda"), MetricName: str(q.MetricName), Dimensions: []cwtypes.Dimension{{Name: str("FunctionName"), Value: str(functionName)}}},
				Period: i32(seconds), Stat: str(q.Stat),
			},
		})
	}
	out, err := c.CloudWatch.GetMetricData(ctx, &cloudwatch.GetMetricDataInput{StartTime: &start, EndTime: &end, MetricDataQueries: dataQueries})
	if err != nil {
		return nil, err
	}
	results := map[string][]float64{}
	for _, r := range out.MetricDataResults {
		results[deref(r.Id)] = r.Values
	}
	return results, nil
}

// InsightsQuery runs a Logs Insights query and waits for its first result
// row as field → value; nil when there is none or the query fails.
func (c *Clients) InsightsQuery(ctx context.Context, logGroup, query string, start, end time.Time) (map[string]string, error) {
	started, err := c.Logs.StartQuery(ctx, &cloudwatchlogs.StartQueryInput{
		LogGroupName: str(logGroup), StartTime: i64(start.Unix()), EndTime: i64(end.Unix()), QueryString: str(query),
	})
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	for {
		out, err := c.Logs.GetQueryResults(ctx, &cloudwatchlogs.GetQueryResultsInput{QueryId: started.QueryId})
		if err != nil {
			return nil, err
		}
		switch out.Status {
		case logtypes.QueryStatusComplete:
			if len(out.Results) == 0 {
				return nil, nil
			}
			row := map[string]string{}
			for _, f := range out.Results[0] {
				row[deref(f.Field)] = deref(f.Value)
			}
			return row, nil
		case logtypes.QueryStatusFailed, logtypes.QueryStatusCancelled, logtypes.QueryStatusTimeout:
			return nil, nil
		}
		sleep(ctx, 500*time.Millisecond)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
}

// DistributionInfo is a distribution's domain and first alias.
type DistributionInfo struct {
	Domain       string
	CustomDomain string
}

// GetDistributionInfo reads a distribution by ARN; nil on any failure.
func (c *Clients) GetDistributionInfo(ctx context.Context, arn string) *DistributionInfo {
	out, err := c.CloudFront.GetDistribution(ctx, &cloudfront.GetDistributionInput{Id: str(lastPathSegment(arn))})
	if err != nil || out.Distribution == nil {
		return nil
	}
	info := &DistributionInfo{Domain: deref(out.Distribution.DomainName)}
	if cfg := out.Distribution.DistributionConfig; cfg != nil && cfg.Aliases != nil && len(cfg.Aliases.Items) > 0 {
		info.CustomDomain = cfg.Aliases.Items[0]
	}
	return info
}

// TagParameter tags an SSM parameter.
func (c *Clients) TagParameter(ctx context.Context, name string, tags Tags) error {
	var list []ssmtypes.Tag
	for _, k := range tags.keys() {
		list = append(list, ssmtypes.Tag{Key: str(k), Value: str(tags[k])})
	}
	_, err := c.SSM.AddTagsToResource(ctx, &ssm.AddTagsToResourceInput{ResourceType: ssmtypes.ResourceTypeForTaggingParameter, ResourceId: str(name), Tags: list})
	return err
}

// LayerVersionFromArn is the version number at the end of a layer ARN.
func LayerVersionFromArn(arn string) (int64, bool) {
	n, err := strconv.ParseInt(arn[len(arn)-len(lastColonSegment(arn)):], 10, 64)
	return n, err == nil
}

func lastColonSegment(s string) string {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == ':' {
			return s[i+1:]
		}
	}
	return s
}
