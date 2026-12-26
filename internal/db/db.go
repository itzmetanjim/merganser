// Package db is a thin layer over database/sql that lets one set of SQL run on
// SQLite and PostgreSQL. Structs describe tables through `db` tags, and a
// transaction travels in the context, so functions compose without knowing
// whether they run inside one.
package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

// ErrNotFound is returned by One when no row matches.
var ErrNotFound = errors.New("not found")

// DB is an open database.
type DB struct {
	sql *sql.DB
	PG  bool
}

type txKey struct{}

type txState struct {
	tx    *sql.Tx
	after []func()
}

// Open connects to "sqlite:PATH" or a postgres:// URL.
func Open(dsn string) (*DB, error) {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		s, err := sql.Open("pgx", dsn)
		if err != nil {
			return nil, err
		}
		s.SetMaxOpenConns(40)
		s.SetMaxIdleConns(10)
		return &DB{sql: s, PG: true}, s.Ping()
	}
	path := strings.TrimPrefix(dsn, "sqlite:")
	q := "?_txlock=immediate&_pragma=busy_timeout(15000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(OFF)&_pragma=cache_size(-32000)&_pragma=temp_store(MEMORY)"
	s, err := sql.Open("sqlite", "file:"+path+q)
	if err != nil {
		return nil, err
	}
	s.SetMaxOpenConns(16)
	s.SetMaxIdleConns(16)
	return &DB{sql: s}, s.Ping()
}

// Ping checks that the database answers.
func (d *DB) Ping(ctx context.Context) error { return d.sql.PingContext(ctx) }

// Close closes the database.
func (d *DB) Close() error { return d.sql.Close() }

type runner interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
	PrepareContext(context.Context, string) (*sql.Stmt, error)
}

func (d *DB) on(ctx context.Context) runner {
	if st, ok := ctx.Value(txKey{}).(*txState); ok {
		return st.tx
	}
	return d.sql
}

// Tx runs f in a transaction. Nested calls join the outer transaction.
func (d *DB) Tx(ctx context.Context, f func(ctx context.Context) error) error {
	if _, ok := ctx.Value(txKey{}).(*txState); ok {
		return f(ctx)
	}
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	st := &txState{tx: tx}
	done := false
	defer func() {
		if !done {
			tx.Rollback()
		}
	}()
	if err := f(context.WithValue(ctx, txKey{}, st)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	done = true
	for _, g := range st.after {
		g()
	}
	return nil
}

// After runs f once the surrounding transaction has committed, or at once when
// there is none.
func After(ctx context.Context, f func()) {
	if st, ok := ctx.Value(txKey{}).(*txState); ok {
		st.after = append(st.after, f)
		return
	}
	f()
}

// Detach gives a context without the transaction and without cancellation.
func Detach(ctx context.Context) context.Context {
	return context.WithValue(context.WithoutCancel(ctx), txKey{}, nil)
}

// bind rewrites ? placeholders for PostgreSQL and spreads slices for IN (?).
func (d *DB) bind(q string, args []any) (string, []any) {
	var b strings.Builder
	out := make([]any, 0, len(args))
	n, inStr := 0, false
	put := func(v any) {
		if x, ok := v.(bool); ok {
			if x {
				v = int64(1)
			} else {
				v = int64(0)
			}
		} else if s, ok := v.(string); ok && (!utf8.ValidString(s) || strings.IndexByte(s, 0) >= 0) {
			// PostgreSQL refuses such text, and it can come from anywhere: the
			// name of a file, an old commit, a request.
			v = strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "\uFFFD")
		}
		out = append(out, v)
		if d.PG {
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(len(out)))
		} else {
			b.WriteByte('?')
		}
	}
	for i := 0; i < len(q); i++ {
		c := q[i]
		if c == '\'' {
			inStr = !inStr
		}
		if c != '?' || inStr || n >= len(args) {
			b.WriteByte(c)
			continue
		}
		a := args[n]
		n++
		rv := reflect.ValueOf(a)
		if a != nil && rv.Kind() == reflect.Slice && rv.Type().Elem().Kind() != reflect.Uint8 {
			if _, isVal := a.(driver.Valuer); !isVal {
				if rv.Len() == 0 {
					b.WriteString("NULL")
				}
				for j := 0; j < rv.Len(); j++ {
					if j > 0 {
						b.WriteByte(',')
					}
					put(rv.Index(j).Interface())
				}
				continue
			}
		}
		put(a)
	}
	return b.String(), out
}

// Exec runs a statement and returns the number of rows it touched.
func (d *DB) Exec(ctx context.Context, q string, args ...any) (int64, error) {
	q2, a := d.bind(q, args)
	r, err := d.on(ctx).ExecContext(ctx, q2, a...)
	if err != nil {
		return 0, fmt.Errorf("%w (in %s)", err, firstLine(q))
	}
	n, _ := r.RowsAffected()
	return n, nil
}

// Rows runs a query with a callback for each row.
func (d *DB) Rows(ctx context.Context, q string, args []any, f func(scan func(...any) error) error) error {
	q2, a := d.bind(q, args)
	rows, err := d.on(ctx).QueryContext(ctx, q2, a...)
	if err != nil {
		return fmt.Errorf("%w (in %s)", err, firstLine(q))
	}
	defer rows.Close()
	for rows.Next() {
		if err := f(rows.Scan); err != nil {
			return err
		}
	}
	return rows.Err()
}

func firstLine(q string) string {
	if len(q) > 160 {
		q = q[:160]
	}
	return strings.Join(strings.Fields(q), " ")
}

// Tabler names the table that a struct maps to.
type Tabler interface{ Table() string }

type meta struct {
	cols []string
	idx  [][]int
}

var metas sync.Map

func metaOf(t reflect.Type) *meta {
	if m, ok := metas.Load(t); ok {
		return m.(*meta)
	}
	m := &meta{}
	var walk func(t reflect.Type, prefix []int)
	walk = func(t reflect.Type, prefix []int) {
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			ix := append(append([]int{}, prefix...), i)
			if tag := f.Tag.Get("db"); tag != "" && tag != "-" {
				m.cols = append(m.cols, tag)
				m.idx = append(m.idx, ix)
			} else if f.Anonymous && f.Type.Kind() == reflect.Struct && tag != "-" {
				walk(f.Type, ix)
			}
		}
	}
	walk(t, nil)
	metas.Store(t, m)
	return m
}

func dests(v reflect.Value, m *meta) []any {
	out := make([]any, len(m.idx))
	for i, ix := range m.idx {
		f := v.FieldByIndex(ix)
		switch f.Kind() {
		case reflect.String:
			out[i] = &nullString{f}
		case reflect.Int, reflect.Int64:
			out[i] = &nullInt{f}
		case reflect.Bool:
			out[i] = &nullBool{f}
		default:
			out[i] = f.Addr().Interface()
		}
	}
	return out
}

type nullString struct{ v reflect.Value }

func (n *nullString) Scan(src any) error {
	switch x := src.(type) {
	case nil:
		n.v.SetString("")
	case string:
		n.v.SetString(x)
	case []byte:
		n.v.SetString(string(x))
	default:
		n.v.SetString(fmt.Sprint(x))
	}
	return nil
}

type nullInt struct{ v reflect.Value }

func (n *nullInt) Scan(src any) error {
	switch x := src.(type) {
	case nil:
		n.v.SetInt(0)
	case int64:
		n.v.SetInt(x)
	case int32:
		n.v.SetInt(int64(x))
	case float64:
		n.v.SetInt(int64(x))
	case bool:
		if x {
			n.v.SetInt(1)
		} else {
			n.v.SetInt(0)
		}
	case string:
		i, err := strconv.ParseInt(x, 10, 64)
		if err != nil {
			return err
		}
		n.v.SetInt(i)
	case []byte:
		i, err := strconv.ParseInt(string(x), 10, 64)
		if err != nil {
			return err
		}
		n.v.SetInt(i)
	default:
		return fmt.Errorf("can't read %T as a number", src)
	}
	return nil
}

type nullBool struct{ v reflect.Value }

func (n *nullBool) Scan(src any) error {
	switch x := src.(type) {
	case nil:
		n.v.SetBool(false)
	case int64:
		n.v.SetBool(x != 0)
	case int32:
		n.v.SetBool(x != 0)
	case bool:
		n.v.SetBool(x)
	default:
		return fmt.Errorf("can't read %T as a yes or no", src)
	}
	return nil
}

func selectSQL[T Tabler](rest string) string {
	var z T
	m := metaOf(reflect.TypeOf(z))
	var b strings.Builder
	b.WriteString("SELECT ")
	for i, c := range m.cols {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString("t.")
		b.WriteString(c)
	}
	b.WriteString(" FROM ")
	b.WriteString(z.Table())
	b.WriteString(" t ")
	b.WriteString(rest)
	return b.String()
}

// Many loads rows. rest follows "SELECT ... FROM table t" and may join.
func Many[T Tabler](ctx context.Context, d *DB, rest string, args ...any) ([]*T, error) {
	var z T
	m := metaOf(reflect.TypeOf(z))
	out := []*T{}
	err := d.Rows(ctx, selectSQL[T](rest), args, func(scan func(...any) error) error {
		v := new(T)
		if err := scan(dests(reflect.ValueOf(v).Elem(), m)...); err != nil {
			return err
		}
		out = append(out, v)
		return nil
	})
	return out, err
}

// One loads the first matching row, or ErrNotFound.
func One[T Tabler](ctx context.Context, d *DB, rest string, args ...any) (*T, error) {
	if !strings.Contains(rest, "LIMIT") {
		rest += " LIMIT 1"
	}
	l, err := Many[T](ctx, d, rest, args...)
	if err != nil {
		return nil, err
	}
	if len(l) == 0 {
		return nil, ErrNotFound
	}
	return l[0], nil
}

// ByID loads a row by primary key.
func ByID[T Tabler](ctx context.Context, d *DB, id int64) (*T, error) {
	return One[T](ctx, d, "WHERE t.id=?", id)
}

// Vals loads a single column.
func Vals[V any](ctx context.Context, d *DB, q string, args ...any) ([]V, error) {
	out := []V{}
	err := d.Rows(ctx, q, args, func(scan func(...any) error) error {
		var v sql.Null[V]
		if err := scan(&v); err != nil {
			return err
		}
		out = append(out, v.V)
		return nil
	})
	return out, err
}

// Int runs a query that gives one number. No row or NULL is 0.
func (d *DB) Int(ctx context.Context, q string, args ...any) (int64, error) {
	var n int64
	err := d.Rows(ctx, q, args, func(scan func(...any) error) error {
		v := nullInt{reflect.ValueOf(&n).Elem()}
		return scan(&v)
	})
	return n, err
}

// Str runs a query that gives one text. No row or NULL is empty.
func (d *DB) Str(ctx context.Context, q string, args ...any) (string, error) {
	l, err := Vals[string](ctx, d, q, args...)
	if err != nil || len(l) == 0 {
		return "", err
	}
	return l[0], nil
}

// Strs gives a column of texts.
func (d *DB) Strs(ctx context.Context, q string, args ...any) ([]string, error) {
	var out []string
	err := d.Rows(ctx, q, args, func(scan func(...any) error) error {
		var s string
		if err := scan(&s); err != nil {
			return err
		}
		out = append(out, s)
		return nil
	})
	return out, err
}

// Has reports whether a query gives any row.
func (d *DB) Has(ctx context.Context, q string, args ...any) bool {
	found := false
	d.Rows(ctx, q+" LIMIT 1", args, func(func(...any) error) error { found = true; return nil })
	return found
}

// Pairs loads two number columns into a map.
func (d *DB) Pairs(ctx context.Context, q string, args ...any) (map[int64]int64, error) {
	out := map[int64]int64{}
	err := d.Rows(ctx, q, args, func(scan func(...any) error) error {
		var a, b sql.NullInt64
		if err := scan(&a, &b); err != nil {
			return err
		}
		out[a.Int64] = b.Int64
		return nil
	})
	return out, err
}

// Insert adds a row from a pointer to a struct and sets its id field.
func Insert[T Tabler](ctx context.Context, d *DB, row *T) error {
	v := reflect.ValueOf(row).Elem()
	m := metaOf(v.Type())
	var cols, marks []string
	var args []any
	var idField reflect.Value
	for i, c := range m.cols {
		f := v.FieldByIndex(m.idx[i])
		if c == "id" && f.Kind() == reflect.Int64 {
			idField = f
			if f.Int() == 0 {
				continue
			}
		}
		cols = append(cols, c)
		marks = append(marks, "?")
		args = append(args, value(f))
	}
	q := "INSERT INTO " + (*row).Table() + " (" + strings.Join(cols, ",") + ") VALUES (" + strings.Join(marks, ",") + ")"
	if !idField.IsValid() {
		_, err := d.Exec(ctx, q, args...)
		return err
	}
	id, err := d.Int(ctx, q+" RETURNING id", args...)
	if err != nil {
		return err
	}
	idField.SetInt(id)
	return nil
}

func value(f reflect.Value) any {
	x := f.Interface()
	if val, ok := x.(driver.Valuer); ok {
		return val
	}
	switch f.Kind() {
	case reflect.String:
		return f.String()
	case reflect.Int, reflect.Int64:
		return f.Int()
	case reflect.Bool:
		return f.Bool()
	}
	return x
}

// Save writes the named columns of a row back, or all of them.
func Save[T Tabler](ctx context.Context, d *DB, row *T, only ...string) error {
	v := reflect.ValueOf(row).Elem()
	m := metaOf(v.Type())
	var sets []string
	var args []any
	var id int64
	for i, c := range m.cols {
		f := v.FieldByIndex(m.idx[i])
		if c == "id" {
			id = f.Int()
			continue
		}
		if len(only) > 0 && !contains(only, c) {
			continue
		}
		sets = append(sets, c+"=?")
		args = append(args, value(f))
	}
	_, err := d.Exec(ctx, "UPDATE "+(*row).Table()+" SET "+strings.Join(sets, ",")+" WHERE id=?", append(args, id)...)
	return err
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// J is a column that holds JSON.
type J[T any] struct{ V T }

// Scan implements sql.Scanner.
func (j *J[T]) Scan(src any) error {
	var b []byte
	switch x := src.(type) {
	case nil:
		return nil
	case string:
		b = []byte(x)
	case []byte:
		b = x
	default:
		return fmt.Errorf("can't read %T as JSON", src)
	}
	if len(b) == 0 {
		return nil
	}
	return json.Unmarshal(b, &j.V)
}

// Value implements driver.Valuer.
func (j J[T]) Value() (driver.Value, error) {
	b, err := json.Marshal(j.V)
	return string(b), err
}

// MarshalJSON hides the wrapper.
func (j J[T]) MarshalJSON() ([]byte, error) { return json.Marshal(j.V) }

// UnmarshalJSON hides the wrapper.
func (j *J[T]) UnmarshalJSON(b []byte) error { return json.Unmarshal(b, &j.V) }

// Now is the current time as stored: whole seconds.
func Now() int64 { return Time().Unix() }

var shift atomic.Int64

// Time is the current time for records.
func Time() time.Time { return time.Now().Add(-time.Duration(shift.Load())) }

// Shift makes Time run behind by d, so that sample content gets a history.
func Shift(d time.Duration) { shift.Store(int64(d)) }

// Shifted tells by how much.
func Shifted() time.Duration { return time.Duration(shift.Load()) }

// Migrate brings the schema up to date.
func (d *DB) Migrate(ctx context.Context, steps []string) error {
	if _, err := d.Exec(ctx, "CREATE TABLE IF NOT EXISTS schema_version (version BIGINT NOT NULL)"); err != nil {
		return err
	}
	have, err := d.Int(ctx, "SELECT MAX(version) FROM schema_version")
	if err != nil {
		return err
	}
	for i := int(have); i < len(steps); i++ {
		err := d.Tx(ctx, func(ctx context.Context) error {
			for _, s := range strings.Split(d.dialect(steps[i]), ";\n") {
				if s = strings.TrimSpace(s); s == "" {
					continue
				}
				if _, err := d.Exec(ctx, s); err != nil {
					return err
				}
			}
			_, err := d.Exec(ctx, "INSERT INTO schema_version (version) VALUES (?)", i+1)
			return err
		})
		if err != nil {
			return fmt.Errorf("schema step %d: %w", i+1, err)
		}
	}
	return nil
}

func (d *DB) dialect(s string) string {
	id, blob := "INTEGER PRIMARY KEY AUTOINCREMENT", "BLOB"
	if d.PG {
		id, blob = "BIGSERIAL PRIMARY KEY", "BYTEA"
	}
	return strings.NewReplacer("{id}", id, "{blob}", blob).Replace(s)
}
