// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package clusterdelete

import (
	"context"
	"errors"
	"fmt"

	"github.com/podplane/adapters/storage"
)

// UpdateObject replaces the object at key in b with the result of update
// unless update reports no change, writing only if the object hasn't changed
// since it was read. A missing object or bucket needs no update. location
// names the object in errors, such as s3://bucket/key.
func UpdateObject(ctx context.Context, b storage.Bucket, location, key string, update func([]byte) ([]byte, bool, error)) error {
	body, info, err := storage.ReadAll(ctx, b, key)
	if errors.Is(err, storage.ErrNotFound) || errors.Is(err, storage.ErrBucketNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get %s: %w", location, err)
	}
	next, changed, err := update(body)
	if err != nil || !changed {
		return err
	}
	_, err = storage.PutBytes(ctx, b, key, next, storage.PutOptions{ContentType: "application/json", IfMatch: info.Version})
	switch {
	case errors.Is(err, storage.ErrPreconditionFailed):
		return fmt.Errorf("put %s: it changed while Podplane was updating it, so nothing was written; check nothing else is changing the cluster, then retry: %w", location, err)
	case err != nil:
		return fmt.Errorf("put %s: %w", location, err)
	}
	return nil
}
