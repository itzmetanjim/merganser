package db

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Copy moves the records of every table from src into dst. The destination
// must already have the schema (core.Migrate) and hold no records: Copy
// refuses to write over anything. The schema_version table stays out: the
// migration that made the destination stamps it. Tables and columns come
// from the catalogs, so a source that runs an older version copies what it
// has and lets the destination fill the rest with its defaults.
//
// Both kinds of database hold the same values: BIGINT, TEXT and BLOB, and
// nothing refers to anything else, so the rows go over as they are. The ids
// go on where the source would have gone on: the id of something that was
// deleted never comes back for something else.
//
// Copy is for a stopped server: nothing keeps the source from changing
// while it runs.
func Copy(ctx context.Context, src, dst *DB, log func(table string, n int64)) error {
	names, err := src.tables(ctx)
	if err != nil {
		return err
	}
	dnames, err := dst.tables(ctx)
	if err != nil {
		return err
	}
	for _, t := range dnames {
		n, err := dst.Int(ctx, "SELECT COUNT(*) FROM "+quote(t))
		if err != nil {
			return err
		}
		if n > 0 {
			return fmt.Errorf("%s already holds %d records; copy into an empty database", t, n)
		}
	}
	for _, t := range names {
		from, err := src.columns(ctx, t)
		if err != nil {
			return err
		}
		to, err := dst.columns(ctx, t)
		if err != nil {
			return err
		}
		cols := make([]column, 0, len(from))
		var extra []string
		for _, c := range from {
			if i := slices.IndexFunc(to, func(x column) bool { return x.name == c.name }); i >= 0 {
				c.binary = to[i].binary
				cols = append(cols, c)
			} else {
				extra = append(extra, c.name)
			}
		}
		if len(extra) > 0 {
			return fmt.Errorf("%s of the source has %s, which the destination doesn't: run both sides with the same version of merganser", t, strings.Join(extra, ", "))
		}
		if len(cols) == 0 {
			continue
		}
		var list, marks strings.Builder
		for i, c := range cols {
			if i > 0 {
				list.WriteString(", ")
				marks.WriteString(",")
			}
			list.WriteString(quote(c.name))
			if dst.PG {
				marks.WriteString("$" + strconv.Itoa(i+1))
			} else {
				marks.WriteByte('?')
			}
		}
		q := "INSERT INTO " + quote(t) + " (" + list.String() + ") VALUES (" + marks.String() + ")"
		n, err := copyTable(ctx, src, dst, t, cols, q)
		if err != nil {
			return fmt.Errorf("%s: %w", t, err)
		}
		if slices.ContainsFunc(cols, func(c column) bool { return c.name == "id" }) {
			last, err := src.lastID(ctx, t)
			if err == nil {
				err = dst.setLastID(ctx, t, last)
			}
			if err != nil {
				return fmt.Errorf("%s: %w", t, err)
			}
		}
		if log != nil {
			log(t, n)
		}
	}
	return nil
}

func copyTable(ctx context.Context, src, dst *DB, t string, cols []column, q string) (int64, error) {
	var list strings.Builder
	for i, c := range cols {
		if i > 0 {
			list.WriteString(", ")
		}
		list.WriteString(quote(c.name))
	}
	rows, err := src.on(ctx).QueryContext(ctx, "SELECT "+list.String()+" FROM "+quote(t))
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var n int64
	err = dst.Tx(ctx, func(ctx context.Context) error {
		st, err := dst.on(ctx).PrepareContext(ctx, q)
		if err != nil {
			return err
		}
		defer st.Close()
		vals := make([]any, len(cols))
		for i := range vals {
			vals[i] = new(any)
		}
		for rows.Next() {
			if err := rows.Scan(vals...); err != nil {
				return err
			}
			out := make([]any, len(cols))
			for i, c := range cols {
				out[i] = convert(*vals[i].(*any), c.binary, dst.PG)
			}
			if _, err := st.ExecContext(ctx, out...); err != nil {
				return err
			}
			n++
		}
		return rows.Err()
	})
	return n, err
}

// convert makes a value that both kinds of database accept in the column
// that the source kept it in.
func convert(v any, binary, toPG bool) any {
	switch x := v.(type) {
	case nil:
		return nil
	case bool:
		if x {
			return int64(1)
		}
		return int64(0)
	case []byte:
		if binary {
			return x
		}
		return clean(string(x), toPG)
	case string:
		if binary {
			return []byte(x)
		}
		return clean(x, toPG)
	default:
		return v
	}
}

// clean does to text what bind does: PostgreSQL refuses text that isn't
// valid UTF-8 or holds a zero byte.
func clean(s string, toPG bool) string {
	if !toPG {
		return s
	}
	if !utf8.ValidString(s) || strings.IndexByte(s, 0) >= 0 {
		return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "\uFFFD")
	}
	return s
}

// sequence names the PostgreSQL sequence behind the id column of a table.
func (d *DB) sequence(ctx context.Context, t string) (string, error) {
	var seq sql.NullString
	err := d.on(ctx).QueryRowContext(ctx, "SELECT pg_get_serial_sequence($1, 'id')", t).Scan(&seq)
	return seq.String, err
}

// lastID is the highest id that a table has given out, also when its row is
// gone since.
func (d *DB) lastID(ctx context.Context, t string) (int64, error) {
	last, err := d.Int(ctx, "SELECT COALESCE(MAX(id), 0) FROM "+quote(t))
	if err != nil {
		return 0, err
	}
	q, args := "SELECT seq FROM sqlite_sequence WHERE name=?", []any{t}
	if d.PG {
		seq, err := d.sequence(ctx, t)
		if err != nil || seq == "" {
			return last, err
		}
		q, args = "SELECT last_value FROM "+seq+" WHERE is_called", nil
	}
	given, err := d.Int(ctx, q, args...)
	return max(last, given), err
}

// setLastID makes the next INSERT take the number after n.
func (d *DB) setLastID(ctx context.Context, t string, n int64) error {
	if n == 0 {
		return nil
	}
	if d.PG {
		seq, err := d.sequence(ctx, t)
		if err != nil || seq == "" {
			return err
		}
		_, err = d.Exec(ctx, "SELECT setval('"+seq+"', "+strconv.FormatInt(n, 10)+")")
		return err
	}
	var auto string
	if err := d.on(ctx).QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type='table' AND name=?", t).Scan(&auto); err != nil || !strings.Contains(strings.ToUpper(auto), "AUTOINCREMENT") {
		return err
	}
	if _, err := d.Exec(ctx, "DELETE FROM sqlite_sequence WHERE name=?", t); err != nil {
		return err
	}
	_, err := d.Exec(ctx, "INSERT INTO sqlite_sequence (name, seq) VALUES (?, ?)", t, n)
	return err
}

func quote(t string) string { return `"` + strings.ReplaceAll(t, `"`, `""`) + `"` }

type column struct {
	name   string
	binary bool
}

// tables names the tables that hold records, without schema_version.
func (d *DB) tables(ctx context.Context) ([]string, error) {
	q := "SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite\\_%' ESCAPE '\\' AND name <> 'schema_version'"
	if d.PG {
		q = "SELECT tablename FROM pg_tables WHERE schemaname = current_schema() AND tablename <> 'schema_version'"
	}
	l, err := d.Strs(ctx, q)
	if err != nil {
		return nil, err
	}
	slices.Sort(l)
	return l, nil
}

// columns names the columns of a table with whether they hold bytes.
func (d *DB) columns(ctx context.Context, t string) ([]column, error) {
	var rows *sql.Rows
	var err error
	if d.PG {
		rows, err = d.on(ctx).QueryContext(ctx, "SELECT column_name, data_type FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = $1 ORDER BY ordinal_position", t)
	} else {
		rows, err = d.on(ctx).QueryContext(ctx, "PRAGMA table_info("+quote(t)+")")
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []column
	for rows.Next() {
		var c column
		if d.PG {
			var kind string
			if err := rows.Scan(&c.name, &kind); err != nil {
				return nil, err
			}
			c.binary = strings.EqualFold(kind, "bytea")
		} else {
			var _, kind string
			if err := rows.Scan(new(int64), &c.name, &kind, new(any), new(any), new(any)); err != nil {
				return nil, err
			}
			c.binary = strings.EqualFold(kind, "blob")
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
