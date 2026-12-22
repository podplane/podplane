// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package tfprovider

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	gcs "cloud.google.com/go/storage"
	"github.com/podplane/adapters/storage"
	"github.com/podplane/adapters/storage/googlecloudstorage"
	"google.golang.org/api/option"
)

// gcsSeedStore manages create-only Netsy snapshots and public CA reads in GCS.
type gcsSeedStore struct {
	client *gcs.Client
	opts   SeedOptions
}

// bucket returns the named bucket through the shared storage adapter.
func (s *gcsSeedStore) bucket(name string) storage.Bucket {
	return googlecloudstorage.NewFromClient(s.client, googlecloudstorage.Config{Bucket: name})
}

// Metadata reads the snapshot generation and completion marker without its payload.
func (s *gcsSeedStore) Metadata(ctx context.Context) (seedSnapshotMetadata, error) {
	info, err := s.bucket(s.opts.Bucket).Head(ctx, s.opts.objectKey())
	if errors.Is(err, storage.ErrNotFound) {
		return seedSnapshotMetadata{}, errSnapshotAbsent
	}
	if err != nil {
		return seedSnapshotMetadata{}, errors.New("cannot read GCS seed metadata")
	}
	// Cloud Storage always encrypts objects at rest, with Google-managed keys
	// unless the bucket or object names others, so no attribute needs checking:
	// https://cloud.google.com/storage/docs/encryption/default-keys
	// The adapter's version is the object generation.
	return seedSnapshotMetadata{Version: string(info.Version), Completion: info.Metadata[seedCompletionMetadata], Encrypted: true}, nil
}

// RequireEmpty rejects a seed prefix that already contains objects.
func (s *gcsSeedStore) RequireEmpty(ctx context.Context) error {
	bucket, prefix := s.opts.Bucket, s.opts.objectPrefix()
	opts := storage.ListOptions{Limit: 1}
	if prefix != "" {
		opts.Prefix = prefix + "/"
	}
	page, err := s.bucket(bucket).List(ctx, opts)
	if err != nil {
		return fmt.Errorf("check GCS prefix gs://%s/%s is empty: %w", bucket, prefix, err)
	}
	if len(page.Objects) > 0 {
		return fmt.Errorf("GCS prefix gs://%s/%s already contains Netsy state or other objects", bucket, prefix)
	}
	return nil
}

// PublicCA downloads Nstance's public CA certificate with a bounded read.
func (s *gcsSeedStore) PublicCA(ctx context.Context, b *nstanceBootstrapModel) ([]byte, error) {
	key := path.Join(strings.Trim(b.CAPrefix.ValueString(), "/"), "ca.crt")
	r, _, err := s.bucket(b.CABucket.ValueString()).Get(ctx, key, storage.GetOptions{})
	if errors.Is(err, storage.ErrNotFound) {
		return nil, errSnapshotAbsent
	}
	if err != nil {
		return nil, errors.New("cannot read Nstance public CA from GCS")
	}
	defer func() { _ = r.Close() }()
	return readPublicCA(r)
}

// Upload creates the snapshot and completion marker without overwriting an object.
func (s *gcsSeedStore) Upload(ctx context.Context, snapshot []byte, completion string) error {
	_, err := storage.PutBytes(ctx, s.bucket(s.opts.Bucket), s.opts.objectKey(), snapshot, storage.PutOptions{
		Metadata:   map[string]string{seedCompletionMetadata: completion},
		IfNotExist: true,
	})
	if err != nil {
		return errors.New("GCS create-only seed upload failed")
	}
	return nil
}

// newGCSClient returns a GCS client using Application Default Credentials.
func newGCSClient(ctx context.Context, opts SeedOptions) (*gcs.Client, error) {
	clientOpts := []option.ClientOption{}
	if opts.Project != "" {
		clientOpts = append(clientOpts, option.WithQuotaProject(opts.Project))
	}
	client, err := gcs.NewClient(ctx, clientOpts...)
	if err != nil {
		return nil, fmt.Errorf("create GCS client: %w", err)
	}
	return client, nil
}
