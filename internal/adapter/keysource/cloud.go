// SPDX-License-Identifier: AGPL-3.0-only

package keysource

import (
	"context"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"hash/crc32"
	"strings"
	"time"

	kms "cloud.google.com/go/kms/apiv1"
	"cloud.google.com/go/kms/apiv1/kmspb"
	secretmanager "cloud.google.com/go/secretmanager/apiv1"
	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	sdk "github.com/aws/aws-sdk-go-v2/aws"
	awskms "github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"google.golang.org/api/option"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/mycroblog/relay/internal/adapter/aws"
)

// timeout bounds the exchange with a service. The keys are read when the relay starts, and never after: the services
// do not sign (ADR-0005 §6).
const timeout = 30 * time.Second

// GCPSecret reads a secret of Google Cloud Secret Manager: projects/P/secrets/S, whose latest version it takes, or
// projects/P/secrets/S/versions/V.
func GCPSecret(ctx context.Context, name string, opts ...option.ClientOption) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if !strings.Contains(name, "/versions/") {
		name += "/versions/latest"
	}
	c, err := secretmanager.NewClient(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("keysource: Secret Manager: %w", err)
	}
	defer func() { _ = c.Close() }()
	out, err := c.AccessSecretVersion(ctx, &secretmanagerpb.AccessSecretVersionRequest{Name: name})
	if err != nil {
		return nil, fmt.Errorf("keysource: Secret Manager: %w", err)
	}
	p := out.GetPayload()
	if p.DataCrc32C != nil && p.GetDataCrc32C() != checksum(p.GetData()) {
		return nil, errors.New("keysource: Secret Manager: the secret was damaged on its way")
	}
	return p.GetData(), nil
}

func checksum(b []byte) int64 { return int64(crc32.Checksum(b, crc32.MakeTable(crc32.Castagnoli))) }

// AWSSecret reads a secret of AWS Secrets Manager, by its ARN or name.
func AWSSecret(ctx context.Context, name string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cfg, err := aws.Load(ctx)
	if err != nil {
		return nil, fmt.Errorf("keysource: Secrets Manager: %w", err)
	}
	out, err := secretsmanager.NewFromConfig(cfg).GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: sdk.String(name)})
	if err != nil {
		return nil, fmt.Errorf("keysource: Secrets Manager: %w", err)
	}
	if out.SecretString != nil {
		return []byte(*out.SecretString), nil
	}
	return out.SecretBinary, nil
}

// Wrapper encrypts and decrypts with a key of a key management service.
type Wrapper interface {
	Encrypt(ctx context.Context, plain []byte) ([]byte, error)
	Decrypt(ctx context.Context, cipher []byte) ([]byte, error)
	Close() error
}

// NewWrapper returns the wrapper of the key: Cloud KMS for projects/..., AWS KMS otherwise.
func NewWrapper(ctx context.Context, key string, opts ...option.ClientOption) (Wrapper, error) {
	if strings.HasPrefix(key, "projects/") {
		c, err := kms.NewKeyManagementClient(ctx, opts...)
		if err != nil {
			return nil, fmt.Errorf("keysource: Cloud KMS: %w", err)
		}
		return gcpKMS{c, key}, nil
	}
	cfg, err := aws.Load(ctx)
	if err != nil {
		return nil, fmt.Errorf("keysource: AWS KMS: %w", err)
	}
	return awsKMS{awskms.NewFromConfig(cfg), key}, nil
}

type gcpKMS struct {
	c   *kms.KeyManagementClient
	key string
}

func (k gcpKMS) Close() error { return k.c.Close() }

func (k gcpKMS) Encrypt(ctx context.Context, plain []byte) ([]byte, error) {
	out, err := k.c.Encrypt(ctx, &kmspb.EncryptRequest{Name: k.key, Plaintext: plain, PlaintextCrc32C: wrapperspb.Int64(checksum(plain))})
	if err != nil {
		return nil, fmt.Errorf("keysource: Cloud KMS: %w", err)
	}
	if !out.GetVerifiedPlaintextCrc32C() || out.GetCiphertextCrc32C().GetValue() != checksum(out.GetCiphertext()) {
		return nil, errors.New("keysource: Cloud KMS: the key was damaged on its way")
	}
	return out.GetCiphertext(), nil
}

func (k gcpKMS) Decrypt(ctx context.Context, cipher []byte) ([]byte, error) {
	out, err := k.c.Decrypt(ctx, &kmspb.DecryptRequest{Name: k.key, Ciphertext: cipher, CiphertextCrc32C: wrapperspb.Int64(checksum(cipher))})
	if err != nil {
		return nil, fmt.Errorf("keysource: Cloud KMS: %w", err)
	}
	if out.GetPlaintextCrc32C().GetValue() != checksum(out.GetPlaintext()) {
		return nil, errors.New("keysource: Cloud KMS: the key was damaged on its way")
	}
	return out.GetPlaintext(), nil
}

type awsKMS struct {
	c   *awskms.Client
	key string
}

func (awsKMS) Close() error { return nil }

func (k awsKMS) Encrypt(ctx context.Context, plain []byte) ([]byte, error) {
	out, err := k.c.Encrypt(ctx, &awskms.EncryptInput{KeyId: sdk.String(k.key), Plaintext: plain})
	if err != nil {
		return nil, fmt.Errorf("keysource: AWS KMS: %w", err)
	}
	return out.CiphertextBlob, nil
}

func (k awsKMS) Decrypt(ctx context.Context, cipher []byte) ([]byte, error) {
	out, err := k.c.Decrypt(ctx, &awskms.DecryptInput{KeyId: sdk.String(k.key), CiphertextBlob: cipher})
	if err != nil {
		return nil, fmt.Errorf("keysource: AWS KMS: %w", err)
	}
	return out.Plaintext, nil
}

// Wrap encrypts the keys of a PEM text: one line of base64 for each, as a service takes only a few KiB at once.
func Wrap(ctx context.Context, w Wrapper, keys []byte) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var b strings.Builder
	rest := keys
	for {
		var block *pem.Block
		if block, rest = pem.Decode(rest); block == nil {
			break
		}
		c, err := w.Encrypt(ctx, pem.EncodeToMemory(block))
		if err != nil {
			return "", err
		}
		b.WriteString(base64.StdEncoding.EncodeToString(c) + "\n")
	}
	if b.Len() == 0 {
		return "", errors.New("keysource: no PEM to wrap")
	}
	return b.String(), nil
}

// Unwrap decrypts what Wrap wrote: the keys in PEM, in their order.
func Unwrap(ctx context.Context, w Wrapper, wrapped []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var out []byte
	for l := range strings.FieldsSeq(string(wrapped)) {
		c, err := base64.StdEncoding.DecodeString(l)
		if err != nil {
			return nil, fmt.Errorf("keysource: the wrapped key is not base64; `relay keys wrap` writes it: %w", err)
		}
		p, err := w.Decrypt(ctx, c)
		if err != nil {
			return nil, err
		}
		out = append(append(out, p...), '\n')
	}
	return out, nil
}
