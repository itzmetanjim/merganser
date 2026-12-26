package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"

	"github.com/itzmetanjim/merganser/internal/db"
)

// LFSKey is where a large file is stored. Its ID is the hash of its content.
func LFSKey(id string) string { return "lfs/" + id[:2] + "/" + id[2:4] + "/" + id }

// StoreLFS keeps a large file for a repository. It checks the content while it
// is stored, under a name of its own until it is known to be right.
func (a *Service) StoreLFS(ctx context.Context, r *Repo, id string, size int64, body io.Reader) error {
	tmp := LFSKey(id) + ".part-" + RandHex(8)
	sum := sha256.New()
	n, err := a.Blobs.Put(ctx, tmp, io.TeeReader(io.LimitReader(body, size+1), sum))
	defer a.Blobs.Delete(context.WithoutCancel(ctx), tmp)
	if err != nil {
		return err
	}
	if n != size || hex.EncodeToString(sum.Sum(nil)) != id {
		return Bad(422, "The content doesn't match its ID.")
	}
	b, _, err := a.Blobs.Get(ctx, tmp)
	if err != nil {
		return err
	}
	defer b.Close()
	if _, err := a.Blobs.Put(ctx, LFSKey(id), b); err != nil {
		return err
	}
	_, err = a.DB.Exec(ctx, "INSERT INTO lfs_objects (repo_id,oid,size,created_at) VALUES (?,?,?,?) ON CONFLICT DO NOTHING", r.ID, id, size, db.Now())
	return err
}
