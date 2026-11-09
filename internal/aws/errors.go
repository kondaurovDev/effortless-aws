package aws

import (
	"errors"
	"fmt"

	"github.com/aws/smithy-go"
)

func sprintf(format string, args ...any) string { return fmt.Sprintf(format, args...) }

// isCode says the error is an AWS API error with one of the codes.
func isCode(err error, codes ...string) bool {
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	for _, code := range codes {
		if apiErr.ErrorCode() == code {
			return true
		}
	}
	return false
}

// isNotFound covers the "it does not exist" codes across services.
func isNotFound(err error) bool {
	return isCode(err, "ResourceNotFoundException", "NoSuchEntity", "NoSuchEntityException", "NotFound",
		"NoSuchBucket", "NotFoundException", "QueueDoesNotExist", "AWS.SimpleQueueService.NonExistentQueue",
		"NoSuchDistribution", "ServiceNotFoundException", "ClusterNotFoundException", "404")
}

// isConflict covers "already there" codes.
func isConflict(err error) bool {
	return isCode(err, "ResourceConflictException", "ResourceAlreadyExistsException",
		"BucketAlreadyOwnedByYou", "BucketAlreadyExists", "EntityAlreadyExists")
}
