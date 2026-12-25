package core

import (
	"context"
	"io"
	"net/http"

	"github.com/itzmetanjim/merganser/internal/db"
)

// AddUpload keeps a file that somebody put into a comment.
func (a *Service) AddUpload(ctx context.Context, repo int64, name string, body io.Reader) (*Upload, error) {
	u, err := NeedUser(ctx)
	if err != nil {
		return nil, err
	}
	if name = CleanFileName(name); name == "" {
		name = "file"
	}
	key, size, _, err := a.PutBlob(ctx, "upload", body, int64(a.Cfg.Limits.FileMB)<<20)
	if err != nil {
		return nil, err
	}
	_, ct := FileType(name)
	if ct == "" {
		ct = "application/octet-stream"
	}
	x := &Upload{Token: RandToken(32), UserID: u.ID, RepoID: repo, Name: name, ContentType: ct, Size: size, Blob: key, CreatedAt: db.Now()}
	return x, db.Insert(ctx, a.DB, x)
}

// OpenUpload reads such a file back. The address of a file is hard to guess,
// and files of a private repository need access to it as well.
func (a *Service) OpenUpload(ctx context.Context, token string) (*Upload, io.ReadCloser, error) {
	x, err := db.One[Upload](ctx, a.DB, "WHERE t.token=?", token)
	if err != nil {
		return nil, nil, notFound(err)
	}
	if x.RepoID != 0 {
		r, err := a.RepoByID(ctx, x.RepoID)
		if err != nil {
			return nil, nil, ErrNotFound
		}
		if r.Private() {
			if err := a.Need(ctx, r, Read, ""); err != nil {
				return nil, nil, ErrNotFound
			}
		}
	}
	f, _, err := a.Blobs.Get(ctx, x.Blob)
	if err != nil {
		return nil, nil, Bad(http.StatusNotFound, "The file is gone.")
	}
	return x, f, nil
}
