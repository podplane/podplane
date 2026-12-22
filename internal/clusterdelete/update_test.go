// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package clusterdelete

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/podplane/adapters/storage"
	"github.com/podplane/adapters/storage/memory"
)

// TestUpdateObject checks the conditional rewrite of a shard config: it
// writes JSON only when update changes it, ignores a missing object or
// bucket, and never overwrites a concurrent change.
func TestUpdateObject(t *testing.T) {
	ctx := t.Context()
	const key = "shard/zone-a/config.jsonc"
	b := &memory.Bucket{}
	if _, err := storage.PutBytes(ctx, b, key, []byte(`{"groups":1}`), storage.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	set := func(next string) func([]byte) ([]byte, bool, error) {
		return func([]byte) ([]byte, bool, error) { return []byte(next), true, nil }
	}

	if err := UpdateObject(ctx, b, "mem://b/"+key, key, set(`{"groups":0}`)); err != nil {
		t.Fatal(err)
	}
	data, _, err := storage.ReadAll(ctx, b, key)
	if err != nil || string(data) != `{"groups":0}` {
		t.Fatalf("object not updated: %q, %v", data, err)
	}
	if info, err := b.Head(ctx, key); err != nil || info.ContentType != "application/json" {
		t.Fatalf("content type = %q, %v; want application/json", info.ContentType, err)
	}

	before, _ := b.Head(ctx, key)
	unchanged := func(body []byte) ([]byte, bool, error) { return body, false, nil }
	if err := UpdateObject(ctx, b, "mem://b/"+key, key, unchanged); err != nil {
		t.Fatal(err)
	}
	if after, _ := b.Head(ctx, key); after.Version != before.Version {
		t.Fatal("unchanged update rewrote the object")
	}

	called := false
	if err := UpdateObject(ctx, b, "mem://b/missing", "missing", func([]byte) ([]byte, bool, error) { called = true; return nil, true, nil }); err != nil || called {
		t.Fatalf("missing object: err %v, update called %v", err, called)
	}
	if err := UpdateObject(ctx, missingBucket{b}, "mem://gone/"+key, key, set("{}")); err != nil {
		t.Fatalf("missing bucket: %v", err)
	}

	race := func(body []byte) ([]byte, bool, error) {
		if _, err := storage.PutBytes(ctx, b, key, []byte(`{"groups":5}`), storage.PutOptions{}); err != nil {
			t.Fatal(err)
		}
		return []byte(`{"groups":0}`), true, nil
	}
	if err := UpdateObject(ctx, b, "mem://b/"+key, key, race); !errors.Is(err, storage.ErrPreconditionFailed) {
		t.Fatalf("concurrent change: got %v, want ErrPreconditionFailed", err)
	}
	if data, _, _ := storage.ReadAll(ctx, b, key); string(data) != `{"groups":5}` {
		t.Fatalf("concurrent change overwritten: %q", data)
	}
}

// missingBucket is a storage.Bucket whose bucket doesn't exist.
type missingBucket struct{ storage.Bucket }

// Get reports that the bucket doesn't exist.
func (missingBucket) Get(context.Context, string, storage.GetOptions) (io.ReadCloser, storage.ObjectInfo, error) {
	return nil, storage.ObjectInfo{}, storage.ErrBucketNotFound
}
