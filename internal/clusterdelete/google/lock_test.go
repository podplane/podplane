// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package google

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"cloud.google.com/go/storage"
	"google.golang.org/api/option"
)

// lockKey is the GCS backend's lock object for the cluster stack.
const lockKey = "podplane/cluster/default.tflock"

// fakeVersionedGCS is a versioned Cloud Storage bucket named test that serves
// the JSON API requests state locking and bucket emptying make.
type fakeVersionedGCS struct {
	t  *testing.T
	mu sync.Mutex
	// objects maps each generation to its object name.
	objects map[string]string
	// latest maps each object name to its live generation.
	latest map[string]string
	serial int
}

// newFakeVersionedGCS starts a fake holding an archived lock generation and a
// state object, and returns a provider using it.
func newFakeVersionedGCS(t *testing.T) (*fakeVersionedGCS, *Provider) {
	t.Helper()
	f := &fakeVersionedGCS{t: t, objects: map[string]string{"1": lockKey, "2": "state"}, latest: map[string]string{"state": "2"}, serial: 2}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	client, err := storage.NewClient(t.Context(), option.WithEndpoint(server.URL+"/storage/v1/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return f, &Provider{storage: client}
}

// held reports whether the lock is live.
func (f *fakeVersionedGCS) held() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.latest[lockKey] != ""
}

// count returns how many generations remain.
func (f *fakeVersionedGCS) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.objects)
}

// ServeHTTP handles one Cloud Storage JSON API request.
func (f *fakeVersionedGCS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	q := r.URL.Query()
	name := strings.TrimPrefix(r.URL.Path, "/storage/v1/b/test/o/")
	switch {
	case r.Method == "POST":
		name = q.Get("name")
		if q.Get("ifGenerationMatch") == "0" && f.latest[name] != "" {
			w.WriteHeader(http.StatusPreconditionFailed)
			_, _ = fmt.Fprint(w, `{"error":{"code":412,"message":"precondition failed"}}`)
			return
		}
		// The client checks the upload's CRC32C, which the media part holds.
		_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		parts := multipart.NewReader(r.Body, params["boundary"])
		var body []byte
		for i := 0; i < 2; i++ {
			part, err := parts.NextPart()
			if err != nil {
				f.t.Errorf("read upload: %v", err)
				w.WriteHeader(400)
				return
			}
			body, _ = io.ReadAll(part)
		}
		sum := binary.BigEndian.AppendUint32(nil, crc32.Checksum(body, crc32.MakeTable(crc32.Castagnoli)))
		f.serial++
		generation := fmt.Sprint(f.serial)
		f.objects[generation], f.latest[name] = name, generation
		_, _ = fmt.Fprintf(w, `{"name":%q,"generation":%q,"crc32c":%q}`, name, generation, base64.StdEncoding.EncodeToString(sum))
	case r.Method == "GET" && r.URL.Path == "/storage/v1/b/test/o":
		var items []map[string]string
		for generation, name := range f.objects {
			items = append(items, map[string]string{"name": name, "generation": generation})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
	case r.Method == "DELETE":
		generation, live := q.Get("generation"), f.latest[name]
		if match := q.Get("ifGenerationMatch"); match != "" && match != live {
			w.WriteHeader(http.StatusPreconditionFailed)
			_, _ = fmt.Fprint(w, `{"error":{"code":412,"message":"lock replaced"}}`)
			return
		}
		if generation != "" {
			delete(f.objects, generation)
		}
		if generation == "" || generation == live {
			delete(f.latest, name)
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL)
		w.WriteHeader(500)
	}
}

// TestStateLock checks conditional acquisition, retained generations, and
// stale owners.
func TestStateLock(t *testing.T) {
	f, p := newFakeVersionedGCS(t)
	lock, err := p.LockState(t.Context(), "test", lockKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.LockState(t.Context(), "test", lockKey); err == nil || !strings.Contains(err.Error(), "held by another") {
		t.Fatalf("second client acquiring a held lock: got %v, want a held-lock error", err)
	}
	if err := lock.EmptyBucket(t.Context()); err != nil {
		t.Fatal(err)
	}
	if remaining, held := f.count(), f.held(); remaining != 1 || !held {
		t.Fatalf("cleanup must retain only the live lock: objects=%d, held=%t", remaining, held)
	}
	if err := lock.Unlock(t.Context()); err != nil {
		t.Fatal(err)
	}
	if f.count() != 0 {
		t.Fatal("release archived the lock instead of removing its generation")
	}
	old, err := p.LockState(t.Context(), "test", lockKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := old.Unlock(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.LockState(t.Context(), "test", lockKey); err != nil {
		t.Fatal(err)
	}
	if err := old.Unlock(t.Context()); err == nil {
		t.Fatal("stale owner removed a replacement lock")
	}
}
