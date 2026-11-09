package aws

import (
	"context"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/acm"
	"github.com/aws/aws-sdk-go-v2/service/acm/types"
)

// Certificate is an issued certificate and the names it covers.
type Certificate struct {
	Arn            string
	CoveredDomains []string
}

func wildcardOf(domain string) string {
	parts := strings.Split(domain, ".")
	if len(parts) < 2 {
		return domain
	}
	return "*." + strings.Join(parts[1:], ".")
}

func coversDomain(domain string, covered []string) bool {
	wildcard := wildcardOf(domain)
	for _, d := range covered {
		if d == domain || d == wildcard {
			return true
		}
	}
	return false
}

// FindCertificate is an issued us-east-1 certificate covering the domain,
// exactly or by wildcard — what CloudFront needs for a custom domain.
func (c *Clients) FindCertificate(ctx context.Context, domain string) (*Certificate, error) {
	var token *string
	for {
		page, err := c.ACM.ListCertificates(ctx, &acm.ListCertificatesInput{CertificateStatuses: []types.CertificateStatus{types.CertificateStatusIssued}, NextToken: token})
		if err != nil {
			return nil, err
		}
		for _, cert := range page.CertificateSummaryList {
			if cert.CertificateArn == nil {
				continue
			}
			covered := cert.SubjectAlternativeNameSummaries
			if len(covered) == 0 && cert.DomainName != nil {
				covered = []string{*cert.DomainName}
			}
			if coversDomain(domain, covered) {
				debugf("Found ACM certificate: %s covering %s", *cert.CertificateArn, domain)
				return &Certificate{Arn: *cert.CertificateArn, CoveredDomains: covered}, nil
			}
		}
		if page.NextToken == nil {
			break
		}
		token = page.NextToken
	}
	return nil, fmt.Errorf("no issued ACM certificate found in us-east-1 covering %q — create one in AWS Certificate Manager (us-east-1) for your domain and validate it via DNS before deploying", domain)
}
