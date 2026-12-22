// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package clusterdelete

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"time"
)

// StateLock protects teardown from other clients using the engine's backend lock.
// EmptyBucket removes everything except the owned lock. Unlock removes only that
// lock; callers must never empty the bucket again after releasing it.
type StateLock interface {
	EmptyBucket(ctx context.Context) error
	Unlock(ctx context.Context) error
}

// StateLockHeldError explains that the lock at location already exists, so
// another run holds it.
func StateLockHeldError(location string, err error) error {
	return fmt.Errorf("state lock %s is held by another OpenTofu/Terraform or Podplane run; wait for it to finish and retry, or if none is running, remove the stale lock with `tofu force-unlock`: %w", location, err)
}

// StateLockInfo encodes the lock record OpenTofu and Terraform read, matching
// OpenTofu's statemgr.LockInfo (internal/states/statemgr/locker.go): the same
// JSON field names, with Path set as each backend's Lock sets it. ID is any
// unique string; OpenTofu's are UUIDs.
func StateLockInfo(path string) ([]byte, error) {
	host, _ := os.Hostname()
	return json.Marshal(struct {
		ID, Operation, Info, Who, Version string
		Created                           time.Time
		Path                              string
	}{
		ID: rand.Text(), Operation: "OperationTypeApply", Info: "Podplane cluster delete",
		Who: os.Getenv("USER") + "@" + host, Created: time.Now().UTC(), Path: path,
	})
}
