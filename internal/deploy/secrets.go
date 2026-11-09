package deploy

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"regexp"
	"strconv"

	"github.com/google/uuid"

	"github.com/kondaurovDev/effortless-aws/internal/aws"
	"github.com/kondaurovDev/effortless-aws/internal/discover"
)

// RequiredSecret is an SSM parameter a handler reads.
type RequiredSecret struct {
	SSMPath     string
	PropName    string
	SSMKey      string
	HandlerName string
	// Generate, when set, lets the deploy mint the value.
	Generate string
}

// CollectRequiredSecrets lists every secret across handlers, once per SSM
// path.
func CollectRequiredSecrets(d *discover.Discovered, project, stage string) []RequiredSecret {
	return collectRequiredSecrets(d, project, stage)
}

func collectRequiredSecrets(d *discover.Discovered, project, stage string) []RequiredSecret {
	var out []RequiredSecret
	seen := map[string]bool{}
	for _, h := range d.Flatten() {
		for _, s := range h.Config.SecretEntries {
			path := ssmPath(project, stage, s.SSMKey)
			if seen[path] {
				continue
			}
			seen[path] = true
			out = append(out, RequiredSecret{SSMPath: path, PropName: s.PropName, SSMKey: s.SSMKey, HandlerName: h.ExportName, Generate: s.Generate})
		}
	}
	return out
}

// missingSecrets are the required secrets SSM does not have.
func missingSecrets(ctx context.Context, clients *aws.Clients, secrets []RequiredSecret) ([]RequiredSecret, error) {
	if len(secrets) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(secrets))
	for _, s := range secrets {
		names = append(names, s.SSMPath)
	}
	existing, err := clients.ExistingParameters(ctx, names)
	if err != nil {
		return nil, err
	}
	var missing []RequiredSecret
	for _, s := range secrets {
		if !existing[s.SSMPath] {
			missing = append(missing, s)
		}
	}
	return missing, nil
}

var hexSpec = regexp.MustCompile(`^hex:(\d+)$`)
var base64Spec = regexp.MustCompile(`^base64:(\d+)$`)

// generateSecret mints a value from a spec: "uuid", "hex:N" or "base64:N"
// (N random bytes).
func generateSecret(spec string) (string, error) {
	if spec == "uuid" {
		return uuid.NewString(), nil
	}
	if m := hexSpec.FindStringSubmatch(spec); m != nil {
		n, _ := strconv.Atoi(m[1])
		return hex.EncodeToString(randomBytes(n)), nil
	}
	if m := base64Spec.FindStringSubmatch(spec); m != nil {
		n, _ := strconv.Atoi(m[1])
		return base64.RawURLEncoding.EncodeToString(randomBytes(n)), nil
	}
	return "", fmt.Errorf("unknown generate spec %q: use \"hex:N\", \"base64:N\", or \"uuid\"", spec)
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

// CFSigning is the CloudFront signed-cookie key material a stage shares.
type CFSigning struct {
	// KeySSMPath holds the private key.
	KeySSMPath  string
	PublicKeyID string
	KeyGroupID  string
}

// generateRSAKeyPair is a 2048-bit key as PKCS#8 private and SPKI public
// PEM, the shapes the Node CLI wrote.
func generateRSAKeyPair() (privatePEM, publicPEM string, err error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", "", err
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", "", err
	}
	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return "", "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public})), nil
}

// publicPEMFromPrivate derives the SPKI public key from a PKCS#8 private
// key PEM.
func publicPEMFromPrivate(privatePEM string) (string, error) {
	block, _ := pem.Decode([]byte(privatePEM))
	if block == nil {
		return "", fmt.Errorf("CloudFront signing key in SSM is not PEM")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return "", err
	}
	rsaKey, ok := key.(*rsa.PrivateKey)
	if !ok {
		return "", fmt.Errorf("CloudFront signing key is not RSA")
	}
	public, err := x509.MarshalPKIXPublicKey(&rsaKey.PublicKey)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public})), nil
}

// ensureCFSigning makes sure the stage has a signing key pair in SSM, a
// CloudFront public key and a key group for it.
func ensureCFSigning(ctx context.Context, clients *aws.Clients, project, stage string) (*CFSigning, bool, error) {
	keyName := project + "-" + stage + "-cf-signing"
	keyPath := ssmPath(project, stage, "cf-signing-key")
	existing, err := clients.ExistingParameters(ctx, []string{keyPath})
	if err != nil {
		return nil, false, err
	}
	var publicPEM string
	created := false
	if !existing[keyPath] {
		privatePEM, pub, err := generateRSAKeyPair()
		if err != nil {
			return nil, false, err
		}
		if err := clients.PutSecureParameter(ctx, keyPath, privatePEM, "CloudFront signing key for effortless-aws: "+keyName); err != nil {
			return nil, false, err
		}
		publicPEM = pub
		created = true
	} else {
		privatePEM, err := clients.GetParameter(ctx, keyPath)
		if err != nil {
			return nil, false, err
		}
		publicPEM, err = publicPEMFromPrivate(privatePEM)
		if err != nil {
			return nil, false, err
		}
	}
	publicKeyID, err := clients.EnsurePublicKey(ctx, keyName, publicPEM)
	if err != nil {
		return nil, false, err
	}
	keyGroupID, err := clients.EnsureKeyGroup(ctx, keyName, []string{publicKeyID})
	if err != nil {
		return nil, false, err
	}
	return &CFSigning{KeySSMPath: keyPath, PublicKeyID: publicKeyID, KeyGroupID: keyGroupID}, created, nil
}
