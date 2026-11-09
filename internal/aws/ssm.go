package aws

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"
)

func sprintErr(format string, args ...any) error { return fmt.Errorf(format, args...) }

// ExistingParameters says which of the names exist in SSM (10 per call).
func (c *Clients) ExistingParameters(ctx context.Context, names []string) (map[string]bool, error) {
	out := map[string]bool{}
	for i := 0; i < len(names); i += 10 {
		end := i + 10
		if end > len(names) {
			end = len(names)
		}
		page, err := c.SSM.GetParameters(ctx, &ssm.GetParametersInput{Names: names[i:end], WithDecryption: boolp(false)})
		if err != nil {
			return nil, err
		}
		for _, p := range page.Parameters {
			if p.Name != nil {
				out[*p.Name] = true
			}
		}
	}
	return out, nil
}

// PutSecureParameter writes a SecureString parameter, overwriting any value.
func (c *Clients) PutSecureParameter(ctx context.Context, name, value, description string) error {
	input := &ssm.PutParameterInput{Name: str(name), Value: str(value), Type: types.ParameterTypeSecureString, Overwrite: boolp(true)}
	if description != "" {
		input.Description = str(description)
	}
	_, err := c.SSM.PutParameter(ctx, input)
	return err
}

// GetParameter reads a parameter's decrypted value.
func (c *Clients) GetParameter(ctx context.Context, name string) (string, error) {
	out, err := c.SSM.GetParameter(ctx, &ssm.GetParameterInput{Name: str(name), WithDecryption: boolp(true)})
	if err != nil {
		return "", err
	}
	return deref(out.Parameter.Value), nil
}

// DeleteParameter deletes a parameter; missing is fine.
func (c *Clients) DeleteParameter(ctx context.Context, name string) error {
	_, err := c.SSM.DeleteParameter(ctx, &ssm.DeleteParameterInput{Name: str(name)})
	if err != nil && (isNotFound(err) || isCode(err, "ParameterNotFound")) {
		return nil
	}
	return err
}

// ParametersByPath lists the parameters under a path prefix.
func (c *Clients) ParametersByPath(ctx context.Context, path string) ([]string, error) {
	var names []string
	var token *string
	for {
		page, err := c.SSM.GetParametersByPath(ctx, &ssm.GetParametersByPathInput{Path: str(path), Recursive: boolp(true), NextToken: token})
		if err != nil {
			return nil, err
		}
		for _, p := range page.Parameters {
			names = append(names, deref(p.Name))
		}
		if page.NextToken == nil {
			return names, nil
		}
		token = page.NextToken
	}
}
