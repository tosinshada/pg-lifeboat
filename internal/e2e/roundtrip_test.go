//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// seedRoundTrip creates two databases with a non-default owner, encoding and
// a mix of objects and non-ASCII text.
func seedRoundTrip(t *testing.T, s pgServer) {
	t.Helper()
	s.exec(t, "postgres",
		`CREATE ROLE shop_owner LOGIN PASSWORD 'shop-pw'`,
		`CREATE ROLE legacy_owner`,
		`CREATE ROLE shop_reader`,
		`CREATE DATABASE shop OWNER shop_owner`,
		`CREATE DATABASE legacy OWNER legacy_owner ENCODING 'LATIN1' LC_COLLATE 'C' LC_CTYPE 'C' TEMPLATE template0`,
	)
	s.exec(t, "shop",
		`GRANT ALL ON SCHEMA public TO shop_owner`,
		`SET ROLE shop_owner`,
		`CREATE TABLE customers (id serial PRIMARY KEY, name text NOT NULL, city text)`,
		`CREATE INDEX customers_city ON customers (city)`,
		`CREATE SEQUENCE order_no START 1000`,
		`CREATE TABLE orders (id bigint PRIMARY KEY DEFAULT nextval('order_no'), customer_id int REFERENCES customers, total numeric(10,2), note text)`,
		`CREATE VIEW big_orders AS SELECT id, customer_id, total FROM orders WHERE total > 100`,
		`INSERT INTO customers (name, city) VALUES ('Zoë', 'Zürich'), ('Łukasz', 'Kraków'), ('東京太郎', '東京'), ('Ñandú', NULL)`,
		`INSERT INTO orders (customer_id, total, note) SELECT 1 + g % 4, (g * 7 % 300)::numeric / 1.5, 'order ' || g || ' – ✓' FROM generate_series(1, 2000) AS g`,
		`GRANT SELECT ON big_orders TO shop_reader`,
	)
	s.exec(t, "legacy",
		`CREATE TABLE people (id int PRIMARY KEY, name text)`,
		`INSERT INTO people VALUES (1, 'café'), (2, 'Müller'), (3, 'plain')`,
		`ALTER TABLE people OWNER TO legacy_owner`,
	)
}

// fingerprint describes a database's schema and data.
type fingerprint struct {
	Owner, Encoding, Collate string
	Objects                  []string
	Columns                  []string
	Indexes                  []string
	Views                    []string
	Grants                   []string
	Tables                   map[string]string
	Sequences                map[string]string
}

func strings1(t *testing.T, c *pgx.Conn, sql string) []string {
	t.Helper()
	rows, err := c.Query(context.Background(), sql)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func takeFingerprint(t *testing.T, s pgServer, db string) fingerprint {
	t.Helper()
	ctx := context.Background()
	var f fingerprint
	admin := s.connect(t, "postgres")
	if err := admin.QueryRow(ctx, `SELECT pg_get_userbyid(datdba), pg_encoding_to_char(encoding), datcollate FROM pg_database WHERE datname = $1`, db).
		Scan(&f.Owner, &f.Encoding, &f.Collate); err != nil {
		t.Fatalf("reading database %s: %v", db, err)
	}
	c := s.connect(t, db)
	f.Objects = strings1(t, c, `SELECT c.relname || ':' || c.relkind::text || ':' || pg_get_userbyid(c.relowner) FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'public' ORDER BY 1`)
	f.Columns = strings1(t, c, `SELECT table_name || '.' || column_name || ':' || data_type || ':' || is_nullable || ':' || coalesce(column_default, '')
		FROM information_schema.columns WHERE table_schema = 'public' ORDER BY table_name, ordinal_position`)
	f.Indexes = strings1(t, c, `SELECT indexdef FROM pg_indexes WHERE schemaname = 'public' ORDER BY 1`)
	f.Views = strings1(t, c, `SELECT viewname || ':' || definition FROM pg_views WHERE schemaname = 'public' ORDER BY 1`)
	f.Grants = strings1(t, c, `SELECT table_name || ':' || grantee || ':' || privilege_type FROM information_schema.role_table_grants
		WHERE table_schema = 'public' ORDER BY 1`)
	f.Tables = map[string]string{}
	// Views are compared by their rows too, since their text differs
	// between majors.
	for _, tbl := range strings1(t, c, `SELECT tablename FROM pg_tables WHERE schemaname = 'public' UNION SELECT viewname FROM pg_views WHERE schemaname = 'public' ORDER BY 1`) {
		var n int64
		var sum string
		q := fmt.Sprintf(`SELECT count(*), md5(coalesce(string_agg(t::text, '|' ORDER BY t::text), '')) FROM %s AS t`, pgx.Identifier{tbl}.Sanitize())
		if err := c.QueryRow(ctx, q).Scan(&n, &sum); err != nil {
			t.Fatal(err)
		}
		f.Tables[tbl] = fmt.Sprintf("%d rows, md5 %s", n, sum)
	}
	f.Sequences = map[string]string{}
	for _, seq := range strings1(t, c, `SELECT sequencename FROM pg_sequences WHERE schemaname = 'public' ORDER BY 1`) {
		var v string
		if err := c.QueryRow(ctx, `SELECT coalesce(last_value::text, 'unset') FROM pg_sequences WHERE sequencename = $1`, seq).Scan(&v); err != nil {
			t.Fatal(err)
		}
		f.Sequences[seq] = v
	}
	return f
}

func compareDatabases(t *testing.T, src pgServer, srcDB string, dst pgServer, dstDB string) {
	t.Helper()
	want := takeFingerprint(t, src, srcDB)
	got := takeFingerprint(t, dst, dstDB)
	if src.Major != dst.Major {
		// pg_get_viewdef output changed in PostgreSQL 16 (no table
		// qualifiers); the view rows are still compared.
		want.Views, got.Views = nil, nil
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s restored as %s differs:\n got %+v\nwant %+v", srcDB, dstDB, got, want)
	}
	if len(want.Tables) == 0 {
		t.Errorf("%s has no tables to compare", srcDB)
	}
}

func TestRoundTrip(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	major := sourceMajor(t)
	src := e.startPostgres(major, "source")
	dst := e.startPostgres(major, "target")
	seedRoundTrip(t, src)

	r := e.run(e.vars(src), "backup")
	if r.Code != 0 {
		t.Fatalf("backup failed:\n%s", r)
	}
	id := setID(t, r)
	mustContain(t, "backup summary", r.Stdout, "Status:      complete", "Roles file:  stored", "  legacy", "  shop")

	l := e.run(e.vars(src), "list")
	if l.Code != 0 || !strings.Contains(l.Stdout, id+"  complete  3/3") {
		t.Errorf("list:\n%s", l)
	}

	vars := e.vars(src)
	vars["PGL_RESTORE_TARGET_URL"] = dst.SuperURL("postgres")
	rr := e.run(vars, "restore", "--globals", "--databases", "shop,legacy")
	if rr.Code != 0 {
		t.Fatalf("restore failed:\n%s", rr)
	}
	mustContain(t, "restore summary", rr.Stdout, "Backup set:  "+id, "Roles file:  applied", "Databases (2 of 2 restored)")

	compareDatabases(t, src, "shop", dst, "shop")
	compareDatabases(t, src, "legacy", dst, "legacy")
}
