// Package blob stores files under opaque keys, in a directory or in an S3
// bucket.
package blob

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/config"
)

// ErrNotFound means there is no such file.
var ErrNotFound = errors.New("file not found")

// Store keeps files.
type Store interface {
	Put(ctx context.Context, key string, r io.Reader) (int64, error)
	Get(ctx context.Context, key string) (io.ReadSeekCloser, int64, error)
	Delete(ctx context.Context, key string) error
}

// Open picks the store from the configuration.
func Open(c *config.Config) (Store, error) {
	switch c.Storage.Type {
	case "", "file":
		return &files{filepath.Join(c.Instance.Data, "files")}, nil
	case "s3":
		if c.Storage.Bucket == "" || c.Storage.Endpoint == "" {
			return nil, errors.New("storage.bucket and storage.endpoint are needed for s3")
		}
		return &s3{c: c.Storage, tmp: filepath.Join(c.Instance.Data, "tmp")}, nil
	}
	return nil, fmt.Errorf("storage.type must be file or s3, not %q", c.Storage.Type)
}

// NewKey makes a key that nobody can guess, under a prefix.
func NewKey(prefix string) string {
	b := make([]byte, 18)
	rand.Read(b)
	h := hex.EncodeToString(b)
	return prefix + "/" + h[:2] + "/" + h[2:]
}

type files struct{ dir string }

func (f *files) path(key string) (string, error) {
	c := filepath.Clean("/" + key)
	if c == "/" || strings.Contains(key, "..") {
		return "", ErrNotFound
	}
	return filepath.Join(f.dir, c), nil
}

func (f *files) Put(_ context.Context, key string, r io.Reader) (int64, error) {
	p, err := f.path(key)
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return 0, err
	}
	t, err := os.CreateTemp(filepath.Dir(p), ".new-*")
	if err != nil {
		return 0, err
	}
	defer os.Remove(t.Name())
	n, err := io.Copy(t, r)
	if e := t.Close(); err == nil {
		err = e
	}
	if err != nil {
		return n, err
	}
	return n, os.Rename(t.Name(), p)
}

func (f *files) Get(_ context.Context, key string) (io.ReadSeekCloser, int64, error) {
	p, err := f.path(key)
	if err != nil {
		return nil, 0, err
	}
	h, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, ErrNotFound
	}
	if err != nil {
		return nil, 0, err
	}
	st, err := h.Stat()
	if err != nil {
		h.Close()
		return nil, 0, err
	}
	return h, st.Size(), nil
}

func (f *files) Delete(_ context.Context, key string) error {
	p, err := f.path(key)
	if err != nil {
		return nil
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// s3 speaks the S3 protocol with version 4 signatures.
type s3 struct {
	c   config.Storage
	tmp string
}

func (s *s3) url(key string) *url.URL {
	u, _ := url.Parse(s.c.Endpoint)
	if s.c.PathStyle {
		u.Path = "/" + s.c.Bucket + "/" + key
	} else {
		u.Host = s.c.Bucket + "." + u.Host
		u.Path = "/" + key
	}
	return u
}

func (s *s3) do(ctx context.Context, method, key string, body io.Reader, size int64, hash string, extra map[string]string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, s.url(key).String(), body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.ContentLength = size
	}
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	Sign(req, "s3", s.c.Region, s.c.AccessKey, s.c.SecretKey, hash, time.Now())
	return http.DefaultClient.Do(req)
}

func (s *s3) Put(ctx context.Context, key string, r io.Reader) (int64, error) {
	os.MkdirAll(s.tmp, 0o755)
	t, err := os.CreateTemp(s.tmp, "put-*")
	if err != nil {
		return 0, err
	}
	defer os.Remove(t.Name())
	defer t.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(t, h), r)
	if err != nil {
		return n, err
	}
	t.Seek(0, io.SeekStart)
	res, err := s.do(ctx, "PUT", key, io.NopCloser(t), n, hex.EncodeToString(h.Sum(nil)), nil)
	if err != nil {
		return n, err
	}
	return n, s3err(res)
}

func s3err(res *http.Response) error {
	defer res.Body.Close()
	if res.StatusCode < 300 {
		return nil
	}
	if res.StatusCode == 404 {
		return ErrNotFound
	}
	b, _ := io.ReadAll(io.LimitReader(res.Body, 600))
	return fmt.Errorf("storage answered %s: %s", res.Status, bytes.TrimSpace(b))
}

const emptyHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

func (s *s3) Get(ctx context.Context, key string) (io.ReadSeekCloser, int64, error) {
	res, err := s.do(ctx, "HEAD", key, nil, 0, emptyHash, nil)
	if err != nil {
		return nil, 0, err
	}
	if err := s3err(res); err != nil {
		return nil, 0, err
	}
	n, _ := strconv.ParseInt(res.Header.Get("Content-Length"), 10, 64)
	return &remote{s: s, ctx: ctx, key: key, size: n}, n, nil
}

func (s *s3) Delete(ctx context.Context, key string) error {
	res, err := s.do(ctx, "DELETE", key, nil, 0, emptyHash, nil)
	if err != nil {
		return err
	}
	if err := s3err(res); err != ErrNotFound {
		return err
	}
	return nil
}

// remote reads an object from wherever it was last positioned.
type remote struct {
	s    *s3
	ctx  context.Context
	key  string
	size int64
	pos  int64
	body io.ReadCloser
}

func (r *remote) Read(p []byte) (int, error) {
	if r.pos >= r.size {
		return 0, io.EOF
	}
	if r.body == nil {
		res, err := r.s.do(r.ctx, "GET", r.key, nil, 0, emptyHash, map[string]string{"Range": fmt.Sprintf("bytes=%d-", r.pos)})
		if err != nil {
			return 0, err
		}
		if res.StatusCode >= 300 {
			return 0, s3err(res)
		}
		r.body = res.Body
	}
	n, err := r.body.Read(p)
	r.pos += int64(n)
	return n, err
}

func (r *remote) Seek(off int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		off += r.pos
	case io.SeekEnd:
		off += r.size
	}
	if off < 0 {
		return 0, errors.New("seek before the start")
	}
	if off != r.pos {
		r.Close()
		r.pos = off
	}
	return off, nil
}

func (r *remote) Close() error {
	if r.body != nil {
		r.body.Close()
		r.body = nil
	}
	return nil
}

// Sign adds an AWS version 4 signature.
func Sign(req *http.Request, service, region, key, secret, bodyHash string, now time.Time) {
	if region == "" {
		region = "us-east-1"
	}
	now = now.UTC()
	date, stamp := now.Format("20060102"), now.Format("20060102T150405Z")
	req.Header.Set("X-Amz-Date", stamp)
	req.Header.Set("X-Amz-Content-Sha256", bodyHash)
	names := []string{"host"}
	vals := map[string]string{"host": req.URL.Host}
	for k, v := range req.Header {
		l := strings.ToLower(k)
		if strings.HasPrefix(l, "x-amz-") || l == "range" || l == "content-type" {
			names = append(names, l)
			vals[l] = strings.TrimSpace(v[0])
		}
	}
	sort.Strings(names)
	var ch strings.Builder
	for _, n := range names {
		ch.WriteString(n + ":" + vals[n] + "\n")
	}
	signed := strings.Join(names, ";")
	path := req.URL.EscapedPath()
	canon := strings.Join([]string{req.Method, path, req.URL.Query().Encode(), ch.String(), signed, bodyHash}, "\n")
	scope := date + "/" + region + "/" + service + "/aws4_request"
	sum := sha256.Sum256([]byte(canon))
	toSign := "AWS4-HMAC-SHA256\n" + stamp + "\n" + scope + "\n" + hex.EncodeToString(sum[:])
	mac := func(k []byte, s string) []byte { h := hmac.New(sha256.New, k); h.Write([]byte(s)); return h.Sum(nil) }
	k := mac(mac(mac(mac([]byte("AWS4"+secret), date), region), service), "aws4_request")
	req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s", key, scope, signed, hex.EncodeToString(mac(k, toSign))))
}
