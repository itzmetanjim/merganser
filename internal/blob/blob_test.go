package blob

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itzmetanjim/merganser/internal/config"
)

// The example "GET Object" from the documentation of signature version 4.
func TestSign(t *testing.T) {
	q, _ := http.NewRequest("GET", "https://examplebucket.s3.amazonaws.com/test.txt", nil)
	q.Header.Set("Range", "bytes=0-9")
	Sign(q, "s3", "us-east-1", "AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", emptyHash, time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC))
	if a := q.Header.Get("Authorization"); !strings.HasSuffix(a, "Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41") {
		t.Error(a)
	}
}

func TestStores(t *testing.T) {
	var mu sync.Mutex
	have := map[string][]byte{}
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		at, _ := time.Parse("20060102T150405Z", r.Header.Get("X-Amz-Date"))
		q := r.Clone(r.Context())
		q.URL.Host = r.Host
		Sign(q, "s3", "here", "key", "secret", r.Header.Get("X-Amz-Content-Sha256"), at)
		if q.Header.Get("Authorization") != r.Header.Get("Authorization") {
			http.Error(w, "SignatureDoesNotMatch", 403)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		k, ok := strings.CutPrefix(r.URL.Path, "/bucket/")
		b, there := have[k]
		switch {
		case !ok:
			w.WriteHeader(400)
		case r.Method == "PUT":
			have[k], _ = io.ReadAll(r.Body)
		case !there:
			w.WriteHeader(404)
		case r.Method == "DELETE":
			delete(have, k)
			w.WriteHeader(204)
		default:
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(b))
		}
	}))
	defer h.Close()
	ctx := context.Background()
	for _, kind := range []string{"file", "s3"} {
		c := config.Default()
		c.Instance.Data = t.TempDir()
		c.Storage = config.Storage{Type: kind, Endpoint: h.URL, Region: "here", Bucket: "bucket", AccessKey: "key", SecretKey: "secret", PathStyle: true}
		s, err := Open(c)
		if err != nil {
			t.Fatal(kind, err)
		}
		k := NewKey("test")
		if n, err := s.Put(ctx, k, strings.NewReader("low water at dawn")); err != nil || n != 17 {
			t.Fatal(kind, n, err)
		}
		r, n, err := s.Get(ctx, k)
		if err != nil || n != 17 {
			t.Fatal(kind, n, err)
		}
		if b, err := io.ReadAll(r); string(b) != "low water at dawn" || err != nil {
			t.Error(kind, string(b), err)
		}
		r.Seek(4, io.SeekStart)
		b := make([]byte, 5)
		if _, err := io.ReadFull(r, b); string(b) != "water" || err != nil {
			t.Error(kind, string(b), err)
		}
		r.Close()
		if err := s.Delete(ctx, k); err != nil {
			t.Error(kind, err)
		}
		if _, _, err := s.Get(ctx, k); err != ErrNotFound {
			t.Error(kind, "after deleting:", err)
		}
		if err := s.Delete(ctx, k); err != nil {
			t.Error(kind, "twice:", err)
		}
	}
}
