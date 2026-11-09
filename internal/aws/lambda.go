package aws

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"sort"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/lambda"
	"github.com/aws/aws-sdk-go-v2/service/lambda/types"
)

// Status says what an ensure did.
type Status string

const (
	Created   Status = "created"
	Updated   Status = "updated"
	Unchanged Status = "unchanged"
)

// NodeRuntime is the Lambda runtime every handler runs on.
const NodeRuntime = types.Runtime("nodejs24.x")

// LambdaConfig describes one function. All functions are arm64 (Graviton):
// cheaper, better price-performance; Lambda@Edge needs x86_64.
type LambdaConfig struct {
	Project string
	Stage   string
	Name    string
	RoleArn string
	Code    []byte
	// Memory in MB.
	Memory int
	// Timeout in seconds.
	Timeout int
	// Handler defaults to "index.handler".
	Handler      string
	Tags         Tags
	Layers       []string
	Environment  map[string]string
	Architecture types.Architecture
	// Edge deploys through the us-east-1 client.
	Edge bool
}

// LambdaResult is the function's ARN and what happened to it.
type LambdaResult struct {
	FunctionArn string
	Status      Status
}

func codeHash(code []byte) string {
	sum := sha256.Sum256(code)
	return base64.StdEncoding.EncodeToString(sum[:])
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	sa := append([]string{}, a...)
	sb := append([]string{}, b...)
	sort.Strings(sa)
	sort.Strings(sb)
	for i := range sa {
		if sa[i] != sb[i] {
			return false
		}
	}
	return true
}

func (c *Clients) lambdaFor(edge bool) *lambda.Client {
	if edge {
		return c.LambdaEdge
	}
	return c.Lambda
}

// EnsureLambda creates the function or updates whatever differs: code (by
// SHA-256), architecture, memory, timeout, handler, runtime, layers,
// environment. Tags are synced on every run.
func (c *Clients) EnsureLambda(ctx context.Context, cfg LambdaConfig) (*LambdaResult, error) {
	client := c.lambdaFor(cfg.Edge)
	functionName := StdName(cfg.Project, cfg.Stage, cfg.Name)
	handler := cfg.Handler
	if handler == "" {
		handler = "index.handler"
	}
	arch := cfg.Architecture
	if arch == "" {
		arch = types.ArchitectureArm64
	}
	env := cfg.Environment
	if env == nil {
		env = map[string]string{}
	}
	var environment *types.Environment
	if len(env) > 0 {
		environment = &types.Environment{Variables: env}
	}
	var layers []string
	if len(cfg.Layers) > 0 {
		layers = cfg.Layers
	}

	existing, err := client.GetFunction(ctx, &lambda.GetFunctionInput{FunctionName: str(functionName)})
	if err != nil && !isNotFound(err) {
		return nil, err
	}

	if existing != nil && existing.Configuration != nil {
		current := existing.Configuration
		codeChanged := deref(current.CodeSha256) != codeHash(cfg.Code)
		var currentLayers []string
		for _, l := range current.Layers {
			if l.Arn != nil {
				currentLayers = append(currentLayers, *l.Arn)
			}
		}
		layersChanged := !sameSet(currentLayers, cfg.Layers)
		currentEnv := map[string]string{}
		if current.Environment != nil {
			currentEnv = current.Environment.Variables
		}
		envChanged := len(currentEnv) != len(env)
		if !envChanged {
			for k, v := range env {
				if currentEnv[k] != v {
					envChanged = true
					break
				}
			}
		}
		currentArch := types.ArchitectureX8664
		if len(current.Architectures) > 0 {
			currentArch = current.Architectures[0]
		}
		archChanged := currentArch != arch
		configChanged := int(derefI32(current.MemorySize)) != cfg.Memory ||
			int(derefI32(current.Timeout)) != cfg.Timeout ||
			deref(current.Handler) != handler ||
			current.Runtime != NodeRuntime ||
			layersChanged || envChanged

		if !codeChanged && !archChanged && !configChanged {
			debugf("Function %s unchanged, skipping update", functionName)
			return &LambdaResult{FunctionArn: deref(current.FunctionArn), Status: Unchanged}, nil
		}
		if codeChanged || archChanged {
			debugf("Updating function code: %s", functionName)
			if _, err := client.UpdateFunctionCode(ctx, &lambda.UpdateFunctionCodeInput{
				FunctionName: str(functionName), ZipFile: cfg.Code, Architectures: []types.Architecture{arch},
			}); err != nil {
				return nil, err
			}
			if err := c.waitForFunctionActive(ctx, client, functionName); err != nil {
				return nil, err
			}
		}
		if configChanged {
			debugf("Updating function config: %s", functionName)
			update := &lambda.UpdateFunctionConfigurationInput{
				FunctionName: str(functionName), MemorySize: i32(cfg.Memory), Timeout: i32(cfg.Timeout),
				Handler: str(handler), Runtime: NodeRuntime, Layers: layers, Environment: environment,
			}
			if layers == nil {
				update.Layers = []string{}
			}
			if environment == nil {
				update.Environment = &types.Environment{Variables: map[string]string{}}
			}
			if _, err := client.UpdateFunctionConfiguration(ctx, update); err != nil {
				if !isConflict(err) {
					return nil, err
				}
				if err := c.waitForFunctionActive(ctx, client, functionName); err != nil {
					return nil, err
				}
				if _, err := client.UpdateFunctionConfiguration(ctx, update); err != nil {
					return nil, err
				}
			}
			if err := c.waitForFunctionActive(ctx, client, functionName); err != nil {
				return nil, err
			}
		}
		if len(cfg.Tags) > 0 {
			if _, err := client.TagResource(ctx, &lambda.TagResourceInput{Resource: current.FunctionArn, Tags: cfg.Tags}); err != nil {
				return nil, err
			}
		}
		return &LambdaResult{FunctionArn: deref(current.FunctionArn), Status: Updated}, nil
	}

	debugf("Creating function: %s", functionName)
	created, err := client.CreateFunction(ctx, &lambda.CreateFunctionInput{
		FunctionName:  str(functionName),
		Role:          str(cfg.RoleArn),
		Code:          &types.FunctionCode{ZipFile: cfg.Code},
		Handler:       str(handler),
		Runtime:       NodeRuntime,
		Architectures: []types.Architecture{arch},
		MemorySize:    i32(cfg.Memory),
		Timeout:       i32(cfg.Timeout),
		Tags:          cfg.Tags,
		Layers:        layers,
		Environment:   environment,
	})
	if err != nil {
		return nil, err
	}
	if err := c.waitForFunctionActive(ctx, client, functionName); err != nil {
		return nil, err
	}
	return &LambdaResult{FunctionArn: deref(created.FunctionArn), Status: Created}, nil
}

func derefI32(n *int32) int32 {
	if n == nil {
		return 0
	}
	return *n
}

// waitForFunctionActive polls until the function is Active with no update
// in flight: 15 tries, 2 seconds apart.
func (c *Clients) waitForFunctionActive(ctx context.Context, client *lambda.Client, functionName string) error {
	debugf("Waiting for function %s to be active", functionName)
	var last string
	for i := 0; i < 15; i++ {
		out, err := client.GetFunction(ctx, &lambda.GetFunctionInput{FunctionName: str(functionName)})
		if err == nil && out.Configuration != nil {
			state := out.Configuration.State
			update := out.Configuration.LastUpdateStatus
			if state == types.StateActive && (update == "" || update == types.LastUpdateStatusSuccessful) {
				return nil
			}
			last = fmt.Sprintf("state %s, update status %s", state, update)
		} else if err != nil {
			last = err.Error()
		}
		sleep(ctx, 2*time.Second)
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return fmt.Errorf("function %s did not become active: %s", functionName, last)
}

// PublishVersion publishes a version; Lambda@Edge needs a versioned ARN.
func (c *Clients) PublishVersion(ctx context.Context, functionName string, edge bool) (versionArn string, err error) {
	out, err := c.lambdaFor(edge).PublishVersion(ctx, &lambda.PublishVersionInput{FunctionName: str(functionName)})
	if err != nil {
		return "", err
	}
	return deref(out.FunctionArn), nil
}

// EnsureEdgePermission lets the CloudFront replicator read the function.
func (c *Clients) EnsureEdgePermission(ctx context.Context, functionName string) error {
	_, err := c.LambdaEdge.AddPermission(ctx, &lambda.AddPermissionInput{
		FunctionName: str(functionName), StatementId: str("replicator"),
		Action: str("lambda:GetFunction"), Principal: str("replicator.lambda.amazonaws.com"),
	})
	if err != nil && isConflict(err) {
		return nil
	}
	return err
}

// EnsureFunctionURL gives the function a public URL with open CORS, in the
// given invoke mode ("BUFFERED" by default).
func (c *Clients) EnsureFunctionURL(ctx context.Context, functionName string, invokeMode types.InvokeMode) (string, error) {
	if invokeMode == "" {
		invokeMode = types.InvokeModeBuffered
	}
	cors := &types.Cors{AllowOrigins: []string{"*"}, AllowMethods: []string{"*"}, AllowHeaders: []string{"*"}}
	existing, err := c.Lambda.GetFunctionUrlConfig(ctx, &lambda.GetFunctionUrlConfigInput{FunctionName: str(functionName)})
	if err == nil {
		if _, err := c.Lambda.UpdateFunctionUrlConfig(ctx, &lambda.UpdateFunctionUrlConfigInput{
			FunctionName: str(functionName), AuthType: types.FunctionUrlAuthTypeNone, InvokeMode: invokeMode, Cors: cors,
		}); err != nil {
			return "", err
		}
		return deref(existing.FunctionUrl), nil
	}
	if !isNotFound(err) {
		return "", err
	}
	debugf("Creating Function URL for: %s", functionName)
	created, err := c.Lambda.CreateFunctionUrlConfig(ctx, &lambda.CreateFunctionUrlConfigInput{
		FunctionName: str(functionName), AuthType: types.FunctionUrlAuthTypeNone, InvokeMode: invokeMode, Cors: cors,
	})
	if err != nil {
		return "", err
	}
	return deref(created.FunctionUrl), nil
}

// AddFunctionURLPublicAccess lets anyone invoke the function through its URL.
func (c *Clients) AddFunctionURLPublicAccess(ctx context.Context, functionName string) error {
	statements := []struct {
		id, action string
		urlAuth    types.FunctionUrlAuthType
	}{
		{"function-url-public", "lambda:InvokeFunctionUrl", types.FunctionUrlAuthTypeNone},
		{"function-url-invoke", "lambda:InvokeFunction", ""},
	}
	for _, s := range statements {
		input := &lambda.AddPermissionInput{FunctionName: str(functionName), StatementId: str(s.id), Action: str(s.action), Principal: str("*")}
		if s.urlAuth != "" {
			input.FunctionUrlAuthType = s.urlAuth
		}
		if _, err := c.Lambda.AddPermission(ctx, input); err != nil && !isConflict(err) {
			return err
		}
	}
	return nil
}

// AddS3LambdaPermission lets a bucket invoke the function.
func (c *Clients) AddS3LambdaPermission(ctx context.Context, functionArn, bucketName string) error {
	accountID := arnField(functionArn, 4)
	_, err := c.Lambda.AddPermission(ctx, &lambda.AddPermissionInput{
		FunctionName: str(functionArn), StatementId: str("s3-" + bucketName), Action: str("lambda:InvokeFunction"),
		Principal: str("s3.amazonaws.com"), SourceArn: str("arn:aws:s3:::" + bucketName), SourceAccount: str(accountID),
	})
	if err != nil && isConflict(err) {
		return nil
	}
	return err
}

// DeleteLambda deletes the function; a missing one is fine.
func (c *Clients) DeleteLambda(ctx context.Context, functionName string, edge bool) error {
	debugf("Deleting Lambda function: %s", functionName)
	_, err := c.lambdaFor(edge).DeleteFunction(ctx, &lambda.DeleteFunctionInput{FunctionName: str(functionName)})
	if err != nil && isNotFound(err) {
		return nil
	}
	return err
}

// GetFunctionConfig is the function's configuration, or nil when absent.
func (c *Clients) GetFunctionConfig(ctx context.Context, functionName string) (*types.FunctionConfiguration, error) {
	out, err := c.Lambda.GetFunction(ctx, &lambda.GetFunctionInput{FunctionName: str(functionName)})
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return out.Configuration, nil
}
