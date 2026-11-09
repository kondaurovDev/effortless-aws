package aws

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/aws-sdk-go-v2/service/sesv2/types"
)

// DKIMRecord is one CNAME the domain's DNS needs for SES.
type DKIMRecord struct {
	Name  string
	Value string
}

// SesIdentity is a domain identity's verification state and DKIM records.
type SesIdentity struct {
	Domain      string
	Verified    bool
	DKIMRecords []DKIMRecord
}

func dkimRecords(domain string, attrs *types.DkimAttributes) []DKIMRecord {
	if attrs == nil {
		return nil
	}
	out := make([]DKIMRecord, 0, len(attrs.Tokens))
	for _, token := range attrs.Tokens {
		out = append(out, DKIMRecord{Name: token + "._domainkey." + domain, Value: token + ".dkim.amazonses.com"})
	}
	return out
}

// EnsureSesIdentity creates the domain identity when missing and reports
// whether DKIM has verified.
func (c *Clients) EnsureSesIdentity(ctx context.Context, domain string, tags Tags) (*SesIdentity, error) {
	existing, err := c.SES.GetEmailIdentity(ctx, &sesv2.GetEmailIdentityInput{EmailIdentity: str(domain)})
	if err != nil && !isNotFound(err) {
		return nil, err
	}
	if existing == nil {
		debugf("Creating SES email identity for %s...", domain)
		input := &sesv2.CreateEmailIdentityInput{
			EmailIdentity:         str(domain),
			DkimSigningAttributes: &types.DkimSigningAttributes{NextSigningKeyLength: types.DkimSigningKeyLengthRsa2048Bit},
		}
		for _, k := range tags.keys() {
			input.Tags = append(input.Tags, types.Tag{Key: str(k), Value: str(tags[k])})
		}
		if _, err := c.SES.CreateEmailIdentity(ctx, input); err != nil {
			return nil, err
		}
		created, err := c.SES.GetEmailIdentity(ctx, &sesv2.GetEmailIdentityInput{EmailIdentity: str(domain)})
		if err != nil {
			return nil, err
		}
		return &SesIdentity{Domain: domain, Verified: false, DKIMRecords: dkimRecords(domain, created.DkimAttributes)}, nil
	}
	verified := existing.DkimAttributes != nil && existing.DkimAttributes.Status == types.DkimStatusSuccess
	return &SesIdentity{Domain: domain, Verified: verified, DKIMRecords: dkimRecords(domain, existing.DkimAttributes)}, nil
}

// DeleteSesIdentity deletes the identity; missing is fine.
func (c *Clients) DeleteSesIdentity(ctx context.Context, domain string) error {
	_, err := c.SES.DeleteEmailIdentity(ctx, &sesv2.DeleteEmailIdentityInput{EmailIdentity: str(domain)})
	if err != nil && isNotFound(err) {
		return nil
	}
	return err
}
