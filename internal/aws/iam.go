package aws

import (
	"context"
	"encoding/json"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/iam/types"
)

const basicExecutionPolicyArn = "arn:aws:iam::aws:policy/service-role/AWSLambdaBasicExecutionRole"
const ecsExecutionPolicyArn = "arn:aws:iam::aws:policy/service-role/AmazonECSTaskExecutionRolePolicy"

// iamPropagation is how long a freshly created role takes to be usable by
// the service that assumes it.
const iamPropagation = 10 * time.Second

func assumeRolePolicy(services ...string) string {
	var principal any = services[0]
	if len(services) > 1 {
		principal = services
	}
	doc, _ := json.Marshal(map[string]any{
		"Version": "2012-10-17",
		"Statement": []map[string]any{{
			"Effect":    "Allow",
			"Principal": map[string]any{"Service": principal},
			"Action":    "sts:AssumeRole",
		}},
	})
	return string(doc)
}

func iamTags(tags Tags) []types.Tag {
	if len(tags) == 0 {
		return nil
	}
	out := make([]types.Tag, 0, len(tags))
	for _, k := range tags.keys() {
		out = append(out, types.Tag{Key: str(k), Value: str(tags[k])})
	}
	return out
}

// getRoleArn is the role's ARN, or "" when it does not exist.
func (c *Clients) getRoleArn(ctx context.Context, roleName string) (string, error) {
	out, err := c.IAM.GetRole(ctx, &iam.GetRoleInput{RoleName: str(roleName)})
	if err != nil {
		if isNotFound(err) {
			return "", nil
		}
		return "", err
	}
	return deref(out.Role.Arn), nil
}

// ensureInlinePolicy puts the role's inline policy allowing the actions.
func (c *Clients) ensureInlinePolicy(ctx context.Context, roleName, functionName string, actions []string, resource string) error {
	if resource == "" {
		resource = "*"
	}
	doc, _ := json.Marshal(map[string]any{
		"Version":   "2012-10-17",
		"Statement": []map[string]any{{"Effect": "Allow", "Action": actions, "Resource": resource}},
	})
	_, err := c.IAM.PutRolePolicy(ctx, &iam.PutRolePolicyInput{
		RoleName:       str(roleName),
		PolicyName:     str(functionName + "-inline-policy"),
		PolicyDocument: str(string(doc)),
	})
	return err
}

type roleSpec struct {
	roleName    string
	description string
	trust       string
	managed     []string
	// inline, when set, is put as the inline policy (actions, resource).
	inlineName     string
	inlineActions  []string
	inlineResource string
	tags           Tags
	// tagExisting syncs tags onto an existing role.
	tagExisting bool
}

// ensureRoleSpec creates the role when missing (and waits for IAM to
// propagate) or refreshes its inline policy and tags when present.
func (c *Clients) ensureRoleSpec(ctx context.Context, spec roleSpec) (string, error) {
	arn, err := c.getRoleArn(ctx, spec.roleName)
	if err != nil {
		return "", err
	}
	if arn != "" {
		debugf("Using existing role: %s", spec.roleName)
		if len(spec.inlineActions) > 0 {
			if err := c.ensureInlinePolicy(ctx, spec.roleName, spec.inlineName, spec.inlineActions, spec.inlineResource); err != nil {
				return "", err
			}
		}
		if spec.tagExisting && len(spec.tags) > 0 {
			if _, err := c.IAM.TagRole(ctx, &iam.TagRoleInput{RoleName: str(spec.roleName), Tags: iamTags(spec.tags)}); err != nil {
				return "", err
			}
		}
		return arn, nil
	}

	debugf("Creating role: %s", spec.roleName)
	created, err := c.IAM.CreateRole(ctx, &iam.CreateRoleInput{
		RoleName:                 str(spec.roleName),
		AssumeRolePolicyDocument: str(spec.trust),
		Description:              str(spec.description),
		Tags:                     iamTags(spec.tags),
	})
	if err != nil {
		return "", err
	}
	for _, policyArn := range spec.managed {
		if _, err := c.IAM.AttachRolePolicy(ctx, &iam.AttachRolePolicyInput{RoleName: str(spec.roleName), PolicyArn: str(policyArn)}); err != nil {
			return "", err
		}
	}
	if len(spec.inlineActions) > 0 {
		if err := c.ensureInlinePolicy(ctx, spec.roleName, spec.inlineName, spec.inlineActions, spec.inlineResource); err != nil {
			return "", err
		}
	}
	sleep(ctx, iamPropagation)
	return deref(created.Role.Arn), nil
}

// EnsureRole is a Lambda execution role with basic logging plus the given
// actions on any resource.
func (c *Clients) EnsureRole(ctx context.Context, project, stage, name string, actions []string, tags Tags) (string, error) {
	return c.ensureRoleSpec(ctx, roleSpec{
		roleName:      StdName(project, stage, name) + "-role",
		description:   "Execution role for Lambda function " + name,
		trust:         assumeRolePolicy("lambda.amazonaws.com"),
		managed:       []string{basicExecutionPolicyArn},
		inlineName:    name,
		inlineActions: actions,
		tags:          tags,
		tagExisting:   true,
	})
}

// EnsureEdgeRole is a Lambda@Edge execution role.
func (c *Clients) EnsureEdgeRole(ctx context.Context, project, stage, name string, tags Tags) (string, error) {
	return c.ensureRoleSpec(ctx, roleSpec{
		roleName:    StdName(project, stage, name) + "-role",
		description: "Execution role for Lambda@Edge function " + name,
		trust:       assumeRolePolicy("lambda.amazonaws.com", "edgelambda.amazonaws.com"),
		managed:     []string{basicExecutionPolicyArn},
		tags:        tags,
		tagExisting: true,
	})
}

// EnsureSchedulerRole lets EventBridge Scheduler invoke one Lambda.
func (c *Clients) EnsureSchedulerRole(ctx context.Context, project, stage, name, lambdaArn string, tags Tags) (string, error) {
	return c.ensureRoleSpec(ctx, roleSpec{
		roleName:       StdName(project, stage, name) + "-scheduler-role",
		description:    "EventBridge Scheduler role for " + name,
		trust:          assumeRolePolicy("scheduler.amazonaws.com"),
		inlineName:     name + "-scheduler",
		inlineActions:  []string{"lambda:InvokeFunction"},
		inlineResource: lambdaArn,
		tags:           tags,
		tagExisting:    true,
	})
}

// EnsureEcsTaskRole is what a worker's container runs as.
func (c *Clients) EnsureEcsTaskRole(ctx context.Context, project, stage, name string, actions []string, tags Tags) (string, error) {
	return c.ensureRoleSpec(ctx, roleSpec{
		roleName:      StdName(project, stage, name) + "-task-role",
		description:   "ECS task role for worker " + name,
		trust:         assumeRolePolicy("ecs-tasks.amazonaws.com"),
		inlineName:    name,
		inlineActions: actions,
		tags:          tags,
		tagExisting:   true,
	})
}

// EnsureEcsExecutionRole lets Fargate pull images and write logs; shared by
// the project's workers.
func (c *Clients) EnsureEcsExecutionRole(ctx context.Context, project, stage string, tags Tags) (string, error) {
	return c.ensureRoleSpec(ctx, roleSpec{
		roleName:    project + "-" + stage + "-ecs-execution-role",
		description: "ECS execution role for project " + project,
		trust:       assumeRolePolicy("ecs-tasks.amazonaws.com"),
		managed:     []string{ecsExecutionPolicyArn},
		tags:        tags,
	})
}

// DeleteRole removes the role's inline and managed policies, then the role.
// A missing role is fine.
func (c *Clients) DeleteRole(ctx context.Context, roleName string) error {
	debugf("Deleting IAM role: %s", roleName)
	inline, err := c.IAM.ListRolePolicies(ctx, &iam.ListRolePoliciesInput{RoleName: str(roleName)})
	if err != nil {
		if isNotFound(err) {
			return nil
		}
		return err
	}
	for _, policy := range inline.PolicyNames {
		if _, err := c.IAM.DeleteRolePolicy(ctx, &iam.DeleteRolePolicyInput{RoleName: str(roleName), PolicyName: str(policy)}); err != nil {
			return err
		}
	}
	attached, err := c.IAM.ListAttachedRolePolicies(ctx, &iam.ListAttachedRolePoliciesInput{RoleName: str(roleName)})
	if err != nil && !isNotFound(err) {
		return err
	}
	if attached != nil {
		for _, policy := range attached.AttachedPolicies {
			if _, err := c.IAM.DetachRolePolicy(ctx, &iam.DetachRolePolicyInput{RoleName: str(roleName), PolicyArn: policy.PolicyArn}); err != nil {
				return err
			}
		}
	}
	if _, err := c.IAM.DeleteRole(ctx, &iam.DeleteRoleInput{RoleName: str(roleName)}); err != nil && !isNotFound(err) {
		return err
	}
	return nil
}

// sleep waits unless the context ends first.
func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
