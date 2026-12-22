// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package tfprovider

import (
	"context"
	"errors"
	"io"

	gcs "cloud.google.com/go/storage"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/podplane/adapters/storage"
	"github.com/podplane/adapters/storage/awss3"
	"github.com/podplane/adapters/storage/googlecloudstorage"
)

// caCertificateKey is the object key of the cluster's public Nstance CA certificate.
const caCertificateKey = "cluster/ca.crt"

// caCertificateStore reads and create-only publishes the cluster's public Nstance CA certificate.
type caCertificateStore interface {
	Read(context.Context) ([]byte, error)
	Create(context.Context, []byte) error
	Close() error
}

// newCACertificateStore opens the CA certificate bucket of the model's cloud.
func newCACertificateStore(ctx context.Context, m nstanceCAModel) (caCertificateStore, error) {
	opts := SeedOptions{Bucket: m.Bucket.ValueString(), Region: m.Region.ValueString(), Profile: m.Profile.ValueString(), Project: m.Project.ValueString()}
	if m.Provider.ValueString() == cloudSecretProviderGCPSecretManager {
		client, err := newGCSClient(ctx, opts)
		if err != nil {
			return nil, err
		}
		return newGCSCACertificateStore(client, opts.Bucket), nil
	}
	client, err := newS3Client(ctx, opts)
	if err != nil {
		return nil, err
	}
	return newS3CACertificateStore(client, opts.Bucket), nil
}

// newS3CACertificateStore returns a store that writes the certificate to an
// S3 bucket with SSE-S3 (AES256) encryption.
func newS3CACertificateStore(client *s3.Client, bucket string) *bucketCACertificateStore {
	return &bucketCACertificateStore{
		bucket:  awss3.NewFromClient(client, awss3.Config{Bucket: bucket, ServerSideEncryption: "AES256"}),
		backend: "S3",
	}
}

// newGCSCACertificateStore returns a store for a GCS bucket that closes client when closed.
func newGCSCACertificateStore(client *gcs.Client, bucket string) *bucketCACertificateStore {
	return &bucketCACertificateStore{
		bucket:  googlecloudstorage.NewFromClient(client, googlecloudstorage.Config{Bucket: bucket}),
		backend: "GCS",
		client:  client,
	}
}

// bucketCACertificateStore keeps the CA certificate in an object storage bucket.
type bucketCACertificateStore struct {
	bucket storage.Bucket
	// backend names the bucket's provider, such as S3, in error messages.
	backend string
	// client, if set, is closed by Close.
	client io.Closer
}

// Read returns the stored certificate, or errSnapshotAbsent if there is none.
func (s *bucketCACertificateStore) Read(ctx context.Context) ([]byte, error) {
	r, _, err := s.bucket.Get(ctx, caCertificateKey, storage.GetOptions{})
	if errors.Is(err, storage.ErrNotFound) {
		return nil, errSnapshotAbsent
	}
	if err != nil {
		return nil, errors.New("cannot read Nstance CA certificate from " + s.backend)
	}
	defer func() { _ = r.Close() }()
	return readPublicCA(r)
}

// Create publishes cert only if no certificate exists yet.
func (s *bucketCACertificateStore) Create(ctx context.Context, cert []byte) error {
	if _, err := storage.PutBytes(ctx, s.bucket, caCertificateKey, cert, storage.PutOptions{IfNotExist: true}); err != nil {
		return errors.New("create-only CA certificate publication failed in " + s.backend)
	}
	return nil
}

// Close closes the store's client, if it owns one.
func (s *bucketCACertificateStore) Close() error {
	if s.client == nil {
		return nil
	}
	return s.client.Close()
}
