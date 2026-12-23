// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package clustercreate

import (
	"context"
	"errors"

	"github.com/podplane/adapters/secrets"
	"github.com/podplane/adapters/secrets/awsparameterstore"
	"github.com/podplane/adapters/secrets/googlesecretmanager"

	"github.com/podplane/podplane/internal/clusterconfig"
)

// tunnelStore uses the Nstance secrets backend, not the workload secrets backend.
type tunnelStore interface {
	Read(context.Context) ([]byte, error)
	Create(context.Context, []byte) error
	Name() string
	Close() error
}

var (
	errTunnelSecretExists  = errors.New("credentials secret already exists")
	errTunnelSecretMissing = errors.New("credentials secret doesn't exist")
)

// newTunnelStore opens the cluster's tunnel secret using its infrastructure credentials.
// Its name follows Nstance's secrets prefix, so Nstance finds it on the node.
// The caller must close the store when finished.
func newTunnelStore(ctx context.Context, cfg *clusterconfig.ClusterConfig) (tunnelStore, error) {
	p := cfg.Cluster.Providers[0]
	if p.Kind == "google" {
		store, err := googlesecretmanager.New(ctx, googlesecretmanager.Config{Project: p.Project})
		if err != nil {
			return nil, err
		}
		id := cfg.Cluster.ID + "-" + cfg.Cluster.Tunnel.CredentialSecret
		return &secretTunnelStore{
			store:   store,
			name:    id,
			display: "projects/" + p.Project + "/secrets/" + id,
			close:   store.Close,
		}, nil
	}
	store, err := awsparameterstore.New(ctx, awsparameterstore.Config{Region: p.Region, Profile: p.Profile})
	if err != nil {
		return nil, err
	}
	name := "/" + cfg.Cluster.ID + "/" + cfg.Cluster.Tunnel.CredentialSecret
	return &secretTunnelStore{store: store, name: name, display: name}, nil
}

// secretTunnelStore keeps the credentials in one secret: an encrypted
// Parameter Store value, or a Google Secret Manager secret.
type secretTunnelStore struct {
	store         secrets.Store
	name, display string
	close         func() error
}

// Name returns the secret's full name: its Parameter Store path or Secret
// Manager resource name.
func (s *secretTunnelStore) Name() string { return s.display }

// Close releases the store's connections, if it has any.
func (s *secretTunnelStore) Close() error {
	if s.close == nil {
		return nil
	}
	return s.close()
}

// Read returns the current credentials, or errTunnelSecretMissing. The caller
// should clear the returned bytes.
func (s *secretTunnelStore) Read(ctx context.Context) ([]byte, error) {
	secret, err := s.store.Get(ctx, s.name)
	if errors.Is(err, secrets.ErrNotFound) {
		return nil, errTunnelSecretMissing
	}
	if err != nil {
		return nil, err
	}
	return secret.Value, nil
}

// Create stores the credentials, refusing to replace an existing secret.
func (s *secretTunnelStore) Create(ctx context.Context, value []byte) error {
	_, err := s.store.Create(ctx, s.name, value)
	if errors.Is(err, secrets.ErrAlreadyExists) {
		return errTunnelSecretExists
	}
	return err
}
