package aws

import (
	"context"
	"strconv"

	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

// ECS tags use lowercase key/value fields.
func ecsTags(tags Tags) []types.Tag {
	out := make([]types.Tag, 0, len(tags))
	for _, k := range tags.keys() {
		out = append(out, types.Tag{Key: str(k), Value: str(tags[k])})
	}
	return out
}

// EnsureLogGroup creates the log group when missing.
func (c *Clients) EnsureLogGroup(ctx context.Context, name string) error {
	_, err := c.Logs.CreateLogGroup(ctx, &cloudwatchlogs.CreateLogGroupInput{LogGroupName: str(name)})
	if err != nil && !isConflict(err) {
		return err
	}
	debugf("Log group ready: %s", name)
	return nil
}

// DeleteLogGroup deletes the log group; missing is fine.
func (c *Clients) DeleteLogGroup(ctx context.Context, name string) error {
	debugf("Deleting log group: %s", name)
	_, err := c.Logs.DeleteLogGroup(ctx, &cloudwatchlogs.DeleteLogGroupInput{LogGroupName: str(name)})
	if err != nil && isNotFound(err) {
		return nil
	}
	return err
}

// EnsureCluster is an active Fargate cluster, created when missing.
func (c *Clients) EnsureCluster(ctx context.Context, name string, tags Tags) (string, error) {
	existing, err := c.ECS.DescribeClusters(ctx, &ecs.DescribeClustersInput{Clusters: []string{name}})
	if err != nil {
		return "", err
	}
	for _, cluster := range existing.Clusters {
		if deref(cluster.Status) == "ACTIVE" {
			debugf("Using existing ECS cluster: %s", name)
			return deref(cluster.ClusterArn), nil
		}
	}
	debugf("Creating ECS cluster: %s", name)
	out, err := c.ECS.CreateCluster(ctx, &ecs.CreateClusterInput{
		ClusterName:                     str(name),
		CapacityProviders:               []string{"FARGATE"},
		DefaultCapacityProviderStrategy: []types.CapacityProviderStrategyItem{{CapacityProvider: str("FARGATE"), Weight: 1}},
		Tags:                            ecsTags(tags),
	})
	if err != nil {
		return "", err
	}
	return deref(out.Cluster.ClusterArn), nil
}

// TaskDefinitionInput is a worker's Fargate task.
type TaskDefinitionInput struct {
	Family           string
	ContainerName    string
	Image            string
	Memory           int
	CPU              int
	Environment      map[string]string
	TaskRoleArn      string
	ExecutionRoleArn string
	LogGroup         string
	Region           string
	Tags             Tags
}

// EnsureTaskDefinition registers a new revision and returns its ARN.
func (c *Clients) EnsureTaskDefinition(ctx context.Context, in TaskDefinitionInput) (string, error) {
	debugf("Registering task definition: %s", in.Family)
	var env []types.KeyValuePair
	for _, k := range Tags(in.Environment).keys() {
		env = append(env, types.KeyValuePair{Name: str(k), Value: str(in.Environment[k])})
	}
	out, err := c.ECS.RegisterTaskDefinition(ctx, &ecs.RegisterTaskDefinitionInput{
		Family:                  str(in.Family),
		NetworkMode:             types.NetworkModeAwsvpc,
		RequiresCompatibilities: []types.Compatibility{types.CompatibilityFargate},
		Cpu:                     str(strconv.Itoa(in.CPU)),
		Memory:                  str(strconv.Itoa(in.Memory)),
		TaskRoleArn:             str(in.TaskRoleArn),
		ExecutionRoleArn:        str(in.ExecutionRoleArn),
		ContainerDefinitions: []types.ContainerDefinition{{
			Name: str(in.ContainerName), Image: str(in.Image), Essential: boolp(true), Environment: env,
			LogConfiguration: &types.LogConfiguration{LogDriver: types.LogDriverAwslogs, Options: map[string]string{
				"awslogs-group": in.LogGroup, "awslogs-region": in.Region, "awslogs-stream-prefix": in.ContainerName,
			}},
		}},
		Tags: ecsTags(in.Tags),
	})
	if err != nil {
		return "", err
	}
	return deref(out.TaskDefinition.TaskDefinitionArn), nil
}

// ServiceInput is a worker's ECS service.
type ServiceInput struct {
	Cluster           string
	ServiceName       string
	TaskDefinitionArn string
	Subnets           []string
	SecurityGroups    []string
	AssignPublicIP    bool
	Tags              Tags
}

// EnsureService creates the service idle (desired count 0) or points the
// existing one at the new task definition.
func (c *Clients) EnsureService(ctx context.Context, in ServiceInput) (string, error) {
	network := &types.NetworkConfiguration{AwsvpcConfiguration: &types.AwsVpcConfiguration{
		Subnets: in.Subnets, SecurityGroups: in.SecurityGroups, AssignPublicIp: types.AssignPublicIpDisabled,
	}}
	if in.AssignPublicIP {
		network.AwsvpcConfiguration.AssignPublicIp = types.AssignPublicIpEnabled
	}
	existing, err := c.ECS.DescribeServices(ctx, &ecs.DescribeServicesInput{Cluster: str(in.Cluster), Services: []string{in.ServiceName}})
	if err != nil {
		return "", err
	}
	for _, svc := range existing.Services {
		if deref(svc.Status) == "ACTIVE" {
			debugf("Updating ECS service: %s", in.ServiceName)
			if _, err := c.ECS.UpdateService(ctx, &ecs.UpdateServiceInput{
				Cluster: str(in.Cluster), Service: str(in.ServiceName), TaskDefinition: str(in.TaskDefinitionArn), NetworkConfiguration: network,
			}); err != nil {
				return "", err
			}
			return deref(svc.ServiceArn), nil
		}
	}
	debugf("Creating ECS service: %s", in.ServiceName)
	out, err := c.ECS.CreateService(ctx, &ecs.CreateServiceInput{
		Cluster: str(in.Cluster), ServiceName: str(in.ServiceName), TaskDefinition: str(in.TaskDefinitionArn),
		DesiredCount: i32(0), LaunchType: types.LaunchTypeFargate, NetworkConfiguration: network, Tags: ecsTags(in.Tags),
	})
	if err != nil {
		return "", err
	}
	return deref(out.Service.ServiceArn), nil
}

// DeleteEcsService scales the service to zero and deletes it.
func (c *Clients) DeleteEcsService(ctx context.Context, cluster, service string) error {
	debugf("Deleting ECS service: %s", service)
	if _, err := c.ECS.UpdateService(ctx, &ecs.UpdateServiceInput{Cluster: str(cluster), Service: str(service), DesiredCount: i32(0)}); err != nil && !isNotFound(err) {
		return err
	}
	if _, err := c.ECS.DeleteService(ctx, &ecs.DeleteServiceInput{Cluster: str(cluster), Service: str(service), Force: boolp(true)}); err != nil && !isNotFound(err) {
		return err
	}
	return nil
}

// DeleteEcsCluster deletes an empty cluster; missing is fine.
func (c *Clients) DeleteEcsCluster(ctx context.Context, name string) error {
	debugf("Deleting ECS cluster: %s", name)
	_, err := c.ECS.DeleteCluster(ctx, &ecs.DeleteClusterInput{Cluster: str(name)})
	if err != nil && isNotFound(err) {
		return nil
	}
	return err
}

// DeregisterTaskDefinitions retires every active revision of the family.
func (c *Clients) DeregisterTaskDefinitions(ctx context.Context, family string) error {
	debugf("Deregistering task definitions: %s", family)
	out, err := c.ECS.ListTaskDefinitions(ctx, &ecs.ListTaskDefinitionsInput{FamilyPrefix: str(family), Status: types.TaskDefinitionStatusActive})
	if err != nil {
		if isCode(err, "ClientException") {
			return nil
		}
		return err
	}
	for _, arn := range out.TaskDefinitionArns {
		_, _ = c.ECS.DeregisterTaskDefinition(ctx, &ecs.DeregisterTaskDefinitionInput{TaskDefinition: str(arn)})
	}
	return nil
}

// DefaultVpcSubnets are the default VPC's subnets, where Fargate tasks run
// with no VPC configuration from the user.
func (c *Clients) DefaultVpcSubnets(ctx context.Context) ([]string, error) {
	vpcs, err := c.EC2.DescribeVpcs(ctx, &ec2.DescribeVpcsInput{Filters: []ec2types.Filter{{Name: str("isDefault"), Values: []string{"true"}}}})
	if err != nil {
		return nil, err
	}
	if len(vpcs.Vpcs) == 0 || vpcs.Vpcs[0].VpcId == nil {
		return nil, sprintErr("no default VPC found. Fargate workers require a VPC with subnets. Create a default VPC with: aws ec2 create-default-vpc")
	}
	vpcID := *vpcs.Vpcs[0].VpcId
	subnets, err := c.EC2.DescribeSubnets(ctx, &ec2.DescribeSubnetsInput{Filters: []ec2types.Filter{{Name: str("vpc-id"), Values: []string{vpcID}}}})
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, s := range subnets.Subnets {
		if s.SubnetId != nil {
			ids = append(ids, *s.SubnetId)
		}
	}
	if len(ids) == 0 {
		return nil, sprintErr("default VPC %s has no subnets. Create default subnets with: aws ec2 create-default-subnet", vpcID)
	}
	debugf("Found %d subnets in default VPC %s", len(ids), vpcID)
	return ids, nil
}
