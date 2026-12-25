package transport

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

const lfsType = "application/vnd.git-lfs+json"

// Large file storage. Objects are kept once per content, and a repository
// only gives out those that were uploaded to it.

type lfsObject struct {
	OID     string                `json:"oid"`
	Size    int64                 `json:"size"`
	Auth    bool                  `json:"authenticated,omitempty"`
	Actions map[string]*lfsAction `json:"actions,omitempty"`
	Error   *lfsError             `json:"error,omitempty"`
}

type lfsAction struct {
	Href      string            `json:"href"`
	Header    map[string]string `json:"header,omitempty"`
	ExpiresIn int               `json:"expires_in,omitempty"`
}

type lfsError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Lock is a file that somebody keeps to themselves.
type Lock struct {
	ID        int64  `db:"id"`
	RepoID    int64  `db:"repo_id"`
	Path      string `db:"path"`
	Ref       string `db:"ref"`
	UserID    int64  `db:"user_id"`
	CreatedAt int64  `db:"created_at"`
}

func (Lock) Table() string { return "lfs_locks" }

func validLFS(id string) bool {
	if len(id) != 64 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil && strings.ToLower(id) == id
}

func lfsKey(id string) string { return "lfs/" + id[:2] + "/" + id[2:4] + "/" + id }

func (h *HTTP) lfsFail(w http.ResponseWriter, r *http.Request, err error) {
	code := core.StatusOf(err)
	if (code == 404 || code == 403) && r.Header.Get("Authorization") == "" {
		code = 401
	}
	if code == 401 {
		w.Header().Set("LFS-Authenticate", `Basic realm="Git LFS"`)
		w.Header().Set("WWW-Authenticate", `Basic realm="Git LFS"`)
	}
	w.Header().Set("Content-Type", lfsType)
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]any{"message": err.Error()})
}

func (h *HTTP) lfsJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", lfsType)
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

// LFSAuth gives a signed credential for one repository, for SSH clients.
func LFSAuth(s *core.Service, r *core.Repo, userID int64, op string) (string, map[string]string, int) {
	code := s.Sign("lfs", fmt.Sprintf("%d:%d:%s", r.ID, userID, op), time.Hour)
	return s.Cfg.Instance.URL + "/" + r.Full() + ".git/info/lfs", map[string]string{"Authorization": "RemoteAuth " + strconv.FormatInt(userID, 10) + ":" + op + ":" + code}, 3600
}

func (h *HTTP) lfs(w http.ResponseWriter, r *http.Request, name, rest string) {
	if !h.S.Cfg.Components.LFS {
		h.lfsFail(w, r, core.Bad(404, "Large file storage is turned off on this server."))
		return
	}
	ctx := r.Context()
	t, err := target(ctx, h.S, name, false)
	if err == nil && t.Repo == nil {
		err = core.ErrNotFound
	}
	if err != nil {
		h.lfsFail(w, r, err)
		return
	}
	repo := t.Repo
	canWrite := func() error {
		if repo.Archived {
			return core.Forbid("This repository was archived, so it is read-only.")
		}
		return h.S.NeedPush(ctx, repo, "")
	}
	switch {
	case rest == "objects/batch" && r.Method == http.MethodPost:
		var q struct {
			Operation string
			Transfers []string
			Objects   []lfsObject
			HashAlgo  string `json:"hash_algo"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&q); err != nil {
			h.lfsFail(w, r, core.Bad(422, "The request can't be read."))
			return
		}
		if q.HashAlgo != "" && q.HashAlgo != "sha256" {
			h.lfsFail(w, r, core.Bad(409, "Only sha256 is supported for large files."))
			return
		}
		if q.Operation == "upload" {
			if err := canWrite(); err != nil {
				h.lfsFail(w, r, err)
				return
			}
		}
		base := h.S.Cfg.Instance.URL + "/" + repo.Full() + ".git/info/lfs/objects/"
		for i := range q.Objects {
			o := &q.Objects[i]
			o.Auth = true
			if !validLFS(o.OID) || o.Size < 0 {
				o.Error = &lfsError{422, "That isn't a valid object."}
				continue
			}
			have := h.S.DB.Has(ctx, "SELECT 1 FROM lfs_objects WHERE repo_id=? AND oid=?", repo.ID, o.OID)
			link := func(op string) *lfsAction {
				u := fmt.Sprintf("%s%s?size=%d&code=%s", base, o.OID, o.Size, url.QueryEscape(h.S.Sign("lfs-object", fmt.Sprintf("%s:%d:%s:%d", op, repo.ID, o.OID, o.Size), time.Hour)))
				return &lfsAction{Href: u, ExpiresIn: 3600}
			}
			switch q.Operation {
			case "download":
				if !have {
					o.Error = &lfsError{404, "This object isn't here."}
					continue
				}
				o.Actions = map[string]*lfsAction{"download": link("get")}
			case "upload":
				if max := int64(h.S.Cfg.Limits.UploadMB) << 20; max > 0 && o.Size > max {
					o.Error = &lfsError{413, fmt.Sprintf("The limit is %d MB.", h.S.Cfg.Limits.UploadMB)}
					continue
				}
				if !have {
					o.Actions = map[string]*lfsAction{"upload": link("put")}
				}
			default:
				h.lfsFail(w, r, core.Bad(422, "operation must be upload or download"))
				return
			}
		}
		h.lfsJSON(w, 200, map[string]any{"transfer": "basic", "objects": q.Objects, "hash_algo": "sha256"})
	case strings.HasPrefix(rest, "objects/"):
		h.lfsData(w, r, repo, strings.TrimPrefix(rest, "objects/"))
	case rest == "locks" || strings.HasPrefix(rest, "locks/"):
		h.locks(w, r, repo, strings.TrimPrefix(strings.TrimPrefix(rest, "locks"), "/"), canWrite)
	default:
		h.lfsFail(w, r, core.ErrNotFound)
	}
}

func (h *HTTP) lfsData(w http.ResponseWriter, r *http.Request, repo *core.Repo, id string) {
	ctx := r.Context()
	size, _ := strconv.ParseInt(r.URL.Query().Get("size"), 10, 64)
	op := map[string]string{"GET": "get", "HEAD": "get", "PUT": "put"}[r.Method]
	if !validLFS(id) || op == "" || !h.S.CheckSign("lfs-object", fmt.Sprintf("%s:%d:%s:%d", op, repo.ID, id, size), r.URL.Query().Get("code")) {
		h.lfsFail(w, r, core.Forbid("This link is wrong or has run out."))
		return
	}
	if op == "get" {
		b, _, err := h.S.Blobs.Get(ctx, lfsKey(id))
		if err != nil {
			h.lfsFail(w, r, core.ErrNotFound)
			return
		}
		defer b.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, "", time.Time{}, b)
		return
	}
	// Check the content while it is stored, under a name of its own until it
	// is known to be right.
	tmp := lfsKey(id) + ".part-" + core.RandHex(8)
	sum := sha256.New()
	n, err := h.S.Blobs.Put(ctx, tmp, io.TeeReader(io.LimitReader(r.Body, size+1), sum))
	defer h.S.Blobs.Delete(context.WithoutCancel(ctx), tmp)
	if err != nil {
		h.lfsFail(w, r, err)
		return
	}
	if n != size || hex.EncodeToString(sum.Sum(nil)) != id {
		h.lfsFail(w, r, core.Bad(422, "The content doesn't match its ID."))
		return
	}
	b, _, err := h.S.Blobs.Get(ctx, tmp)
	if err == nil {
		_, err = h.S.Blobs.Put(ctx, lfsKey(id), b)
		b.Close()
	}
	if err == nil {
		_, err = h.S.DB.Exec(ctx, "INSERT INTO lfs_objects (repo_id,oid,size,created_at) VALUES (?,?,?,?) ON CONFLICT DO NOTHING", repo.ID, id, size, db.Now())
	}
	if err != nil {
		h.lfsFail(w, r, err)
		return
	}
	w.WriteHeader(200)
}

func (h *HTTP) lockJSON(ctx context.Context, l *Lock) map[string]any {
	return map[string]any{"id": strconv.FormatInt(l.ID, 10), "path": l.Path, "locked_at": core.ISO(l.CreatedAt), "owner": map[string]any{"name": h.S.UserByID(ctx, l.UserID).Login}}
}

func (h *HTTP) locks(w http.ResponseWriter, r *http.Request, repo *core.Repo, rest string, canWrite func() error) {
	ctx := r.Context()
	me := core.From(ctx).ID()
	var q struct {
		Path  string
		Force bool
		Ref   struct{ Name string }
	}
	if r.Method == http.MethodPost {
		json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&q)
		if err := canWrite(); err != nil {
			h.lfsFail(w, r, err)
			return
		}
	}
	switch {
	case rest == "" && r.Method == http.MethodGet:
		c, args := "WHERE t.repo_id=?", []any{repo.ID}
		if p := r.URL.Query().Get("path"); p != "" {
			c += " AND t.path=?"
			args = append(args, p)
		}
		if id, err := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64); err == nil {
			c += " AND t.id=?"
			args = append(args, id)
		}
		l, err := db.Many[Lock](ctx, h.S.DB, c+" ORDER BY t.id LIMIT 1000", args...)
		if err != nil {
			h.lfsFail(w, r, err)
			return
		}
		out := []any{}
		for _, x := range l {
			out = append(out, h.lockJSON(ctx, x))
		}
		h.lfsJSON(w, 200, map[string]any{"locks": out})
	case rest == "" && r.Method == http.MethodPost:
		if q.Path == "" {
			h.lfsFail(w, r, core.Bad(422, "path is missing"))
			return
		}
		if have, err := db.One[Lock](ctx, h.S.DB, "WHERE t.repo_id=? AND t.path=?", repo.ID, q.Path); err == nil {
			h.lfsJSON(w, 409, map[string]any{"lock": h.lockJSON(ctx, have), "message": "already created lock"})
			return
		}
		l := &Lock{RepoID: repo.ID, Path: q.Path, Ref: q.Ref.Name, UserID: me, CreatedAt: db.Now()}
		if err := db.Insert(ctx, h.S.DB, l); err != nil {
			h.lfsFail(w, r, err)
			return
		}
		h.lfsJSON(w, 201, map[string]any{"lock": h.lockJSON(ctx, l)})
	case rest == "verify" && r.Method == http.MethodPost:
		l, _ := db.Many[Lock](ctx, h.S.DB, "WHERE t.repo_id=? ORDER BY t.id", repo.ID)
		ours, theirs := []any{}, []any{}
		for _, x := range l {
			if x.UserID == me {
				ours = append(ours, h.lockJSON(ctx, x))
			} else {
				theirs = append(theirs, h.lockJSON(ctx, x))
			}
		}
		h.lfsJSON(w, 200, map[string]any{"ours": ours, "theirs": theirs})
	case strings.HasSuffix(rest, "/unlock") && r.Method == http.MethodPost:
		id, _ := strconv.ParseInt(strings.TrimSuffix(rest, "/unlock"), 10, 64)
		l, err := db.ByID[Lock](ctx, h.S.DB, id)
		if err != nil || l.RepoID != repo.ID {
			h.lfsFail(w, r, core.ErrNotFound)
			return
		}
		if l.UserID != me && !(q.Force && h.S.Can(ctx, repo, core.Maintain, "contents")) {
			h.lfsFail(w, r, core.Forbid("%s locked this file.", h.S.UserByID(ctx, l.UserID).Login))
			return
		}
		h.S.DB.Exec(ctx, "DELETE FROM lfs_locks WHERE id=?", id)
		h.lfsJSON(w, 200, map[string]any{"lock": h.lockJSON(ctx, l)})
	default:
		h.lfsFail(w, r, core.ErrNotFound)
	}
}

// remoteAuth reads the credential that SSH clients got from LFSAuth.
func remoteAuth(ctx context.Context, s *core.Service, name, cred string) (*core.Viewer, error) {
	id, rest, _ := strings.Cut(cred, ":")
	op, code, _ := strings.Cut(rest, ":")
	uid, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return nil, core.Bad(401, "Bad credentials")
	}
	parts := strings.Split(strings.TrimSuffix(name, ".git"), "/")
	if len(parts) != 2 {
		return nil, core.ErrNotFound
	}
	r, err := s.FindRepo(ctx, parts[0], parts[1])
	if err != nil || !s.CheckSign("lfs", fmt.Sprintf("%d:%d:%s", r.ID, uid, op), code) {
		return nil, core.Bad(401, "Bad credentials")
	}
	perm := map[string]string{"metadata": "read", "contents": "read"}
	if op == "upload" {
		perm["contents"] = "write"
	}
	v := &core.Viewer{Token: &core.Token{Kind: core.TokenFine, UserID: uid, Permissions: core.Perms{V: perm}, Repos: core.Ints{V: []int64{r.ID}}}}
	if uid == 0 {
		v.Token.Kind = core.TokenDeploy
	} else {
		v.User = s.UserByID(ctx, uid)
	}
	return v, nil
}
