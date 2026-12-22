// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package aws

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// lockKey is the S3 backend's lock object for the cluster stack.
const lockKey = "podplane/cluster.tfstate.tflock"

// fakeVersionedS3 is a versioned S3 bucket named test that serves the
// requests state locking and bucket emptying make.
type fakeVersionedS3 struct {
	t  *testing.T
	mu sync.Mutex
	// versions maps each version ID to its key.
	versions map[string]string
	// latest maps each key to its live version ID.
	latest map[string]string
	// bodies maps each version ID to its content.
	bodies map[string][]byte
	// headers holds the last lock write's request headers.
	headers http.Header
	serial  int
}

// newFakeVersionedS3 starts a fake holding an old lock version, a delete
// marker and a state object, and returns a provider using it.
func newFakeVersionedS3(t *testing.T) (*fakeVersionedS3, *Provider) {
	t.Helper()
	f := &fakeVersionedS3{t: t, versions: map[string]string{"old": lockKey, "data": "state", "marker": lockKey}, latest: map[string]string{"state": "data"}, bodies: map[string][]byte{}}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	return f, &Provider{s3: s3.NewFromConfig(aws.Config{Region: "us-east-1", Credentials: aws.AnonymousCredentials{}}, func(o *s3.Options) {
		o.BaseEndpoint, o.UsePathStyle = aws.String(server.URL), true
	})}
}

// held reports whether the lock is live.
func (f *fakeVersionedS3) held() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.latest[lockKey] != ""
}

// count returns how many versions and delete markers remain.
func (f *fakeVersionedS3) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.versions)
}

// fail writes an S3 error response.
func fail(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `<Error><Code>%s</Code></Error>`, code)
}

// ServeHTTP handles one S3 request.
func (f *fakeVersionedS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/xml")
	key := strings.TrimPrefix(r.URL.Path, "/test/")
	live := f.latest[key]
	switch {
	case r.Method == "PUT":
		f.headers = r.Header.Clone()
		if live != "" && r.Header.Get("If-None-Match") == "*" {
			fail(w, http.StatusPreconditionFailed, "PreconditionFailed")
			return
		}
		body, _ := io.ReadAll(r.Body)
		f.serial++
		id := fmt.Sprint(f.serial)
		f.versions[id], f.latest[key], f.bodies[id] = key, id, body
		w.Header().Set("ETag", `"`+id+`"`)
		w.Header().Set("x-amz-version-id", id)
	case r.Method == "GET" && r.URL.Query().Has("versions"):
		_, _ = fmt.Fprint(w, `<ListVersionsResult>`)
		for id, name := range f.versions {
			tag := "Version"
			if id == "marker" {
				tag = "DeleteMarker"
			}
			_, _ = fmt.Fprintf(w, `<%s><Key>%s</Key><VersionId>%s</VersionId><IsLatest>%t</IsLatest></%s>`, tag, name, id, f.latest[name] == id, tag)
		}
		_, _ = fmt.Fprint(w, `</ListVersionsResult>`)
	case r.Method == "GET" && r.URL.Query().Has("uploads"):
		_, _ = fmt.Fprint(w, `<ListMultipartUploadsResult/>`)
	case r.Method == "POST" && r.URL.Query().Has("delete"):
		var request struct {
			Objects []struct{ Key, VersionId string } `xml:"Object"`
		}
		if err := xml.NewDecoder(r.Body).Decode(&request); err != nil {
			f.t.Error(err)
		}
		for _, object := range request.Objects {
			delete(f.versions, object.VersionId)
			if f.latest[object.Key] == object.VersionId {
				delete(f.latest, object.Key)
			}
		}
		_, _ = fmt.Fprint(w, `<DeleteResult/>`)
	case r.Method == "DELETE":
		if match := r.Header.Get("If-Match"); match != "" && match != `"`+live+`"` {
			fail(w, http.StatusPreconditionFailed, "PreconditionFailed")
			return
		}
		if id := r.URL.Query().Get("versionId"); id != "" {
			delete(f.versions, id)
		} else {
			f.versions["marker"] = key
		}
		delete(f.latest, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		f.t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		w.WriteHeader(500)
	}
}

// TestStateLock verifies the lock record, exclusion, version cleanup and
// ownership-safe release.
func TestStateLock(t *testing.T) {
	f, p := newFakeVersionedS3(t)
	lock, err := p.LockState(t.Context(), "test", lockKey)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	headers, body := f.headers, f.bodies[f.latest[lockKey]]
	f.mu.Unlock()
	if headers.Get("X-Amz-Server-Side-Encryption") != "AES256" || headers.Get("Content-Type") != "application/json" {
		t.Fatalf("lock written without OpenTofu's encryption and content type: %v", headers)
	}
	var info struct{ ID, Operation, Path string }
	if err := json.Unmarshal(body, &info); err != nil || info.ID == "" || info.Operation != "OperationTypeApply" || info.Path != "test/podplane/cluster.tfstate" {
		t.Fatalf("lock info = %+v, %v; want OpenTofu's ID, Operation and Path", info, err)
	}
	if _, err := p.LockState(t.Context(), "test", lockKey); err == nil || !strings.Contains(err.Error(), "held by another") {
		t.Fatalf("second client acquiring a held lock: got %v, want a held-lock error", err)
	}
	if err := lock.EmptyBucket(t.Context()); err != nil {
		t.Fatal(err)
	}
	if remaining, held := f.count(), f.held(); remaining != 1 || !held {
		t.Fatalf("cleanup must retain only the live lock: versions=%d, held=%t", remaining, held)
	}
	if err := lock.Unlock(t.Context()); err != nil {
		t.Fatal(err)
	}
	if f.count() != 0 {
		t.Fatal("lock release left a version or delete marker")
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
		t.Fatal("stale owner removed the replacement lock")
	}
}
