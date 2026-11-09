package aws

import "strings"

// arnField is the n-th colon-separated field of an ARN
// (arn:partition:service:region:account:resource...).
func arnField(arn string, n int) string {
	parts := strings.Split(arn, ":")
	if n < len(parts) {
		return parts[n]
	}
	return ""
}

// ResourceTypeFromArn names the kind of resource an ARN points at, in the
// registry's vocabulary; "" when unknown.
func ResourceTypeFromArn(arn string) string {
	switch {
	case strings.HasPrefix(arn, "arn:aws:lambda:"):
		if strings.Contains(arn, ":layer:") {
			return "lambda-layer"
		}
		return "lambda"
	case strings.HasPrefix(arn, "arn:aws:iam:"):
		return "iam-role"
	case strings.HasPrefix(arn, "arn:aws:dynamodb:"):
		return "dynamodb"
	case strings.HasPrefix(arn, "arn:aws:apigateway:"):
		return "api-gateway"
	case strings.HasPrefix(arn, "arn:aws:s3:"):
		return "s3-bucket"
	case strings.HasPrefix(arn, "arn:aws:cloudfront:"):
		return "cloudfront-distribution"
	case strings.HasPrefix(arn, "arn:aws:sqs:"):
		return "sqs"
	case strings.HasPrefix(arn, "arn:aws:ses:"):
		return "ses"
	case strings.HasPrefix(arn, "arn:aws:scheduler:"):
		return "scheduler"
	case strings.HasPrefix(arn, "arn:aws:ecs:"):
		return "ecs"
	case strings.HasPrefix(arn, "arn:aws:logs:"):
		return "logs"
	}
	return ""
}

// FunctionNameFromArn is the function name of a Lambda ARN.
func FunctionNameFromArn(arn string) string {
	if i := strings.Index(arn, ":function:"); i != -1 {
		rest := arn[i+len(":function:"):]
		if j := strings.Index(rest, ":"); j != -1 {
			return rest[:j]
		}
		return rest
	}
	return ""
}

// lastPathSegment is what follows the final "/" (a distribution ID in a
// CloudFront ARN, a domain in an SES identity ARN).
func lastPathSegment(s string) string {
	if i := strings.LastIndex(s, "/"); i != -1 {
		return s[i+1:]
	}
	return s
}
