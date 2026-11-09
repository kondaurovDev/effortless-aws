package aws

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/service/scheduler"
	"github.com/aws/aws-sdk-go-v2/service/scheduler/types"
)

// ScheduleInput is an EventBridge Scheduler schedule invoking a Lambda.
type ScheduleInput struct {
	Name string
	// Expression is rate(...) or cron(...).
	Expression string
	TargetArn  string
	RoleArn    string
	// Timezone is IANA; empty means UTC.
	Timezone string
	Tags     Tags
}

// EnsureSchedule creates or updates the schedule and returns its ARN.
func (c *Clients) EnsureSchedule(ctx context.Context, in ScheduleInput) (string, error) {
	var timezone *string
	if in.Timezone != "" {
		timezone = str(in.Timezone)
	}
	target := &types.Target{Arn: str(in.TargetArn), RoleArn: str(in.RoleArn)}
	window := &types.FlexibleTimeWindow{Mode: types.FlexibleTimeWindowModeOff}

	existing, err := c.Scheduler.GetSchedule(ctx, &scheduler.GetScheduleInput{Name: str(in.Name)})
	if err != nil && !isNotFound(err) {
		return "", err
	}
	if existing != nil {
		debugf("Updating schedule %s...", in.Name)
		out, err := c.Scheduler.UpdateSchedule(ctx, &scheduler.UpdateScheduleInput{
			Name: str(in.Name), ScheduleExpression: str(in.Expression), ScheduleExpressionTimezone: timezone,
			Target: target, FlexibleTimeWindow: window, State: types.ScheduleStateEnabled,
		})
		if err != nil {
			return "", err
		}
		return deref(out.ScheduleArn), nil
	}
	debugf("Creating schedule %s...", in.Name)
	out, err := c.Scheduler.CreateSchedule(ctx, &scheduler.CreateScheduleInput{
		Name: str(in.Name), ScheduleExpression: str(in.Expression), ScheduleExpressionTimezone: timezone,
		Target: target, FlexibleTimeWindow: window, State: types.ScheduleStateEnabled,
	})
	if err != nil {
		return "", err
	}
	if len(in.Tags) > 0 {
		var tags []types.Tag
		for _, k := range in.Tags.keys() {
			tags = append(tags, types.Tag{Key: str(k), Value: str(in.Tags[k])})
		}
		if _, err := c.Scheduler.TagResource(ctx, &scheduler.TagResourceInput{ResourceArn: out.ScheduleArn, Tags: tags}); err != nil {
			return "", err
		}
	}
	return deref(out.ScheduleArn), nil
}

// DeleteSchedule deletes the schedule; missing is fine.
func (c *Clients) DeleteSchedule(ctx context.Context, name string) error {
	debugf("Deleting schedule: %s", name)
	_, err := c.Scheduler.DeleteSchedule(ctx, &scheduler.DeleteScheduleInput{Name: str(name)})
	if err != nil && isNotFound(err) {
		return nil
	}
	return err
}

// NamedArn is a resource's name and ARN.
type NamedArn struct {
	Name string
	Arn  string
}

// ListSchedulesByPrefix lists schedules whose names start with the prefix
// (Scheduler is not indexed by the tagging API).
func (c *Clients) ListSchedulesByPrefix(ctx context.Context, prefix string) ([]NamedArn, error) {
	var out []NamedArn
	var token *string
	for {
		page, err := c.Scheduler.ListSchedules(ctx, &scheduler.ListSchedulesInput{NamePrefix: str(prefix), NextToken: token})
		if err != nil {
			return nil, err
		}
		for _, s := range page.Schedules {
			if s.Name != nil && s.Arn != nil {
				out = append(out, NamedArn{Name: *s.Name, Arn: *s.Arn})
			}
		}
		if page.NextToken == nil {
			return out, nil
		}
		token = page.NextToken
	}
}

// GetSchedule is the schedule's expression and timezone, or nil when absent.
func (c *Clients) GetSchedule(ctx context.Context, name string) (*scheduler.GetScheduleOutput, error) {
	out, err := c.Scheduler.GetSchedule(ctx, &scheduler.GetScheduleInput{Name: str(name)})
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return out, nil
}
