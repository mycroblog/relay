// SPDX-License-Identifier: AGPL-3.0-only

package keysource_test

import (
	"bytes"
	"context"
	"encoding/pem"
	"hash/crc32"
	"net"
	"strings"
	"testing"

	"cloud.google.com/go/kms/apiv1/kmspb"
	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	sdk "github.com/aws/aws-sdk-go-v2/aws"
	awskms "github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/mycroblog/relay/internal/adapter/aws"
	"github.com/mycroblog/relay/internal/adapter/broker/brokertest"
	"github.com/mycroblog/relay/internal/adapter/keysource"
)

// two blocks of PEM: larger together than AWS KMS takes at once.
var keys = append(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: bytes.Repeat([]byte{1, 2, 3}, 800)}),
	pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: bytes.Repeat([]byte{9}, 2400)})...)

func wraps(t *testing.T, w keysource.Wrapper) {
	t.Helper()
	wrapped, err := keysource.Wrap(t.Context(), w, keys)
	if err != nil || strings.Count(wrapped, "\n") != 2 || strings.Contains(wrapped, "PRIVATE") {
		t.Fatalf("%q %v", wrapped, err)
	}
	plain, err := keysource.Unwrap(t.Context(), w, []byte(wrapped))
	if err != nil || !bytes.Equal(bytes.ReplaceAll(plain, []byte("\n"), nil), bytes.ReplaceAll(keys, []byte("\n"), nil)) {
		t.Fatalf("%q %v", plain, err)
	}
	if _, err := keysource.Unwrap(t.Context(), w, keys); err == nil {
		t.Fatal("a key that is not wrapped")
	}
	if _, err := keysource.Wrap(t.Context(), w, []byte("no key")); err == nil {
		t.Fatal("nothing to wrap")
	}
}

func TestAWS(t *testing.T) {
	brokertest.AWS(t)
	ctx := t.Context()
	cfg, err := aws.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	k, err := awskms.NewFromConfig(cfg).CreateKey(ctx, &awskms.CreateKeyInput{})
	if err != nil {
		t.Fatal(err)
	}
	w, err := keysource.NewWrapper(ctx, *k.KeyMetadata.Arn)
	if err != nil {
		t.Fatal(err)
	}
	wraps(t, w)

	sm := secretsmanager.NewFromConfig(cfg)
	text, binary := brokertest.Name(), brokertest.Name()
	for _, in := range []*secretsmanager.CreateSecretInput{
		{Name: sdk.String(text), SecretString: sdk.String(string(keys))}, {Name: sdk.String(binary), SecretBinary: keys},
	} {
		if _, err := sm.CreateSecret(ctx, in); err != nil {
			t.Fatal(err)
		}
		if got, err := keysource.AWSSecret(ctx, *in.Name); err != nil || !bytes.Equal(got, keys) {
			t.Fatalf("%q %v", got, err)
		}
	}
	if _, err := keysource.AWSSecret(ctx, "none"); err == nil {
		t.Fatal("no such secret")
	}
}

// google answers as Secret Manager and Cloud KMS do: Google has no emulator of them. The real services are checked
// before a release (ADR-0010 §3).
type google struct {
	secretmanagerpb.UnimplementedSecretManagerServiceServer
	kmspb.UnimplementedKeyManagementServiceServer
	damage bool
}

const (
	secretName = "projects/p/secrets/s"
	keyName    = "projects/p/locations/l/keyRings/r/cryptoKeys/k"
)

func crc(b []byte) int64 { return int64(crc32.Checksum(b, crc32.MakeTable(crc32.Castagnoli))) }

func (g *google) sum(b []byte) int64 {
	if g.damage {
		return crc(b) + 1
	}
	return crc(b)
}

func (g *google) AccessSecretVersion(_ context.Context, r *secretmanagerpb.AccessSecretVersionRequest) (*secretmanagerpb.AccessSecretVersionResponse, error) {
	if r.Name != secretName+"/versions/latest" && r.Name != secretName+"/versions/3" {
		return nil, status.Error(codes.NotFound, r.Name)
	}
	return &secretmanagerpb.AccessSecretVersionResponse{Payload: &secretmanagerpb.SecretPayload{Data: keys, DataCrc32C: proto.Int64(g.sum(keys))}}, nil
}

func flip(b []byte) []byte {
	out := bytes.Clone(b)
	for i := range out {
		out[i] ^= 0x5a
	}
	return out
}

func (g *google) Encrypt(_ context.Context, r *kmspb.EncryptRequest) (*kmspb.EncryptResponse, error) {
	if r.Name != keyName {
		return nil, status.Error(codes.NotFound, r.Name)
	}
	c := flip(r.Plaintext)
	return &kmspb.EncryptResponse{Ciphertext: c, CiphertextCrc32C: wrapperspb.Int64(g.sum(c)), VerifiedPlaintextCrc32C: r.PlaintextCrc32C.GetValue() == crc(r.Plaintext)}, nil
}

func (g *google) Decrypt(_ context.Context, r *kmspb.DecryptRequest) (*kmspb.DecryptResponse, error) {
	if r.Name != keyName || r.CiphertextCrc32C.GetValue() != crc(r.Ciphertext) {
		return nil, status.Error(codes.InvalidArgument, r.Name)
	}
	p := flip(r.Ciphertext)
	return &kmspb.DecryptResponse{Plaintext: p, PlaintextCrc32C: wrapperspb.Int64(g.sum(p))}, nil
}

func TestGoogle(t *testing.T) {
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	g := &google{}
	srv := grpc.NewServer()
	secretmanagerpb.RegisterSecretManagerServiceServer(srv, g)
	kmspb.RegisterKeyManagementServiceServer(srv, g)
	go func() { _ = srv.Serve(l) }()
	defer srv.Stop()
	opts := []option.ClientOption{option.WithEndpoint(l.Addr().String()), option.WithoutAuthentication(),
		option.WithGRPCDialOption(grpc.WithTransportCredentials(insecure.NewCredentials()))}

	for _, name := range []string{secretName, secretName + "/versions/3"} {
		if got, err := keysource.GCPSecret(t.Context(), name, opts...); err != nil || !bytes.Equal(got, keys) {
			t.Fatalf("%q %v", got, err)
		}
	}
	if _, err := keysource.GCPSecret(t.Context(), "projects/p/secrets/none", opts...); err == nil {
		t.Fatal("no such secret")
	}
	w, err := keysource.NewWrapper(t.Context(), keyName, opts...)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Close() }()
	wraps(t, w)
	g.damage = true
	if _, err := keysource.GCPSecret(t.Context(), secretName, opts...); err == nil {
		t.Fatal("a damaged secret")
	}
	if _, err := keysource.Wrap(t.Context(), w, keys); err == nil {
		t.Fatal("a damaged key")
	}
}
