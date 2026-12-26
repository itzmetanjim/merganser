package blob

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/itzmetanjim/merganser/internal/config"
)

// FORGE_TEST_S3 names a real server as http://KEY:SECRET@HOST/BUCKET.
func TestRealS3(t *testing.T) {
	c := config.Default()
	c.Instance.Data = t.TempDir()
	u, ok := strings.CutPrefix(os.Getenv("FORGE_TEST_S3"), "http://")
	if !ok {
		t.Skip("FORGE_TEST_S3 isn't set")
	}
	who, at, _ := strings.Cut(u, "@")
	key, secret, _ := strings.Cut(who, ":")
	host, bucket, _ := strings.Cut(at, "/")
	c.Storage = config.Storage{Type: "s3", Endpoint: "http://" + host, Region: "us-east-1", Bucket: bucket, AccessKey: key, SecretKey: secret, PathStyle: true}
	s, err := Open(c)
	if err != nil {
		t.Fatal(err)
	}
	ctx, k, big := context.Background(), NewKey("test"), strings.Repeat("low water at dawn\n", 1<<18)
	if n, err := s.Put(ctx, k, strings.NewReader(big)); err != nil || n != int64(len(big)) {
		t.Fatal(n, err)
	}
	r, n, err := s.Get(ctx, k)
	if err != nil || n != int64(len(big)) {
		t.Fatal(n, err)
	}
	r.Seek(-6, io.SeekEnd)
	if b, err := io.ReadAll(r); string(b) != " dawn\n" || err != nil {
		t.Errorf("%q %v", b, err)
	}
	r.Close()
	if err := s.Delete(ctx, k); err != nil {
		t.Error(err)
	}
	if _, _, err := s.Get(ctx, k); err != ErrNotFound {
		t.Error("after deleting:", err)
	}
}
