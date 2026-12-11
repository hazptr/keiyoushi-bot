package db_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The owner check: every table belongs to the package named on the "-- owner:" line of the
// migration that creates it, and only that package's SQL may name it.
//
// A Go string literal counts as SQL when it holds an upper-case SQL keyword; in it, any known
// table name standing as a whole word counts as a use, however it is written (quoted,
// schema-qualified, in a list, after USING or ONLY). Prose without SQL keywords doesn't count.
// SQL assembled by concatenation ("FROM " + table) is out of reach and left to review.

var (
	ownerLine   = regexp.MustCompile(`^-- owner: ([a-z0-9-]+)\n`)
	createTable = regexp.MustCompile(`(?i)\bCREATE TABLE\s+([a-z_][a-z0-9_]*)`)
	sqlKeyword  = regexp.MustCompile(`\b(SELECT|INSERT|UPDATE|DELETE|TRUNCATE|ALTER|CREATE|DROP|MERGE|COPY|LOCK|` +
		`WITH|FROM|JOIN|USING|INTO|TABLE|RETURNING)\b`)
	sqlComment = regexp.MustCompile(`--[^\n]*`)
	references = regexp.MustCompile(`(?i)\bREFERENCES\s+[\w."]+`)
)

// tablesIn returns the known tables s names, sorted, if s is SQL; nil otherwise.
func tablesIn(s string, known map[string]string) []string {
	if !sqlKeyword.MatchString(s) {
		return nil
	}
	var out []string
	for table := range known {
		if regexp.MustCompile(`(?i)(^|[^a-z0-9_])` + table + `($|[^a-z0-9_])`).MatchString(s) {
			out = append(out, table)
		}
	}
	slices.Sort(out)
	return out
}

// migrationViolations returns the tables a migration of owner names that another package owns,
// apart from foreign keys (REFERENCES).
func migrationViolations(owner, body string, known map[string]string) []string {
	body = references.ReplaceAllString(sqlComment.ReplaceAllString(body, ""), "")
	var out []string
	for _, table := range tablesIn(body, known) {
		if known[table] != owner {
			out = append(out, table)
		}
	}
	return out
}

type migration struct {
	file, owner, body string
}

// readMigrations reads every migration and the owner of each table it creates.
func readMigrations(tb testing.TB) ([]migration, map[string]string) {
	tb.Helper()
	files, err := filepath.Glob("migrations/*.sql")
	if err != nil || len(files) == 0 {
		tb.Fatalf("migrations: %v (%d files)", err, len(files))
	}
	var migs []migration
	owners := map[string]string{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			tb.Fatal(err)
		}
		m := ownerLine.FindSubmatch(b)
		if m == nil {
			tb.Errorf("%s doesn't start with an -- owner: line", f)
			continue
		}
		migs = append(migs, migration{file: f, owner: string(m[1]), body: string(b)})
		for _, c := range createTable.FindAllSubmatch(b, -1) {
			table := strings.ToLower(string(c[1]))
			if prev, ok := owners[table]; ok {
				tb.Errorf("table %s created by %s and %s", table, prev, m[1])
			}
			owners[table] = string(m[1])
		}
	}
	return migs, owners
}

// sqlTables returns, per package directory under root, the known tables its non-test Go string
// literals name.
func sqlTables(tb testing.TB, root string, known map[string]string) map[string]map[string]bool {
	tb.Helper()
	out := map[string]map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		pkg := filepath.Base(filepath.Dir(path))
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			for _, table := range tablesIn(s, known) {
				if out[pkg] == nil {
					out[pkg] = map[string]bool{}
				}
				out[pkg][table] = true
			}
			return true
		})
		return nil
	})
	if err != nil {
		tb.Fatalf("walk %s: %v", root, err)
	}
	return out
}

// TestTableOwners fails when a package's SQL, or a migration, names a table another package
// owns.
func TestTableOwners(t *testing.T) {
	t.Parallel()
	migs, owners := readMigrations(t)
	for _, m := range migs {
		if v := migrationViolations(m.owner, m.body, owners); len(v) > 0 {
			t.Errorf("%s (owner %s) uses tables of other owners: %v", m.file, m.owner, v)
		}
	}
	used := sqlTables(t, "../../internal", owners)
	for pkg, tables := range sqlTables(t, "../../cmd", owners) {
		used["cmd/"+pkg] = tables
	}
	for pkg, tables := range used {
		for table := range tables {
			if owners[table] != pkg {
				t.Errorf("package %s uses table %s, owned by %s", pkg, table, owners[table])
			}
		}
	}
	// The scan must see the queries that exist, or it would pass vacuously.
	for pkg, table := range map[string]string{"modlog": "message_cache", "antispam": "honeypot_hits", "cases": "cases"} {
		if !used[pkg][table] {
			t.Errorf("found no SQL of %s on %s; is the scan broken?", pkg, table)
		}
	}
}

func TestTablesIn(t *testing.T) {
	t.Parallel()
	known := map[string]string{"message_cache": "modlog", "cases": "cases", "case_counters": "cases"}
	tests := []struct {
		name, sql string
		want      []string
	}{
		{"plain", `SELECT count(*) FROM message_cache`, []string{"message_cache"}},
		{"quoted", `SELECT 1 FROM "message_cache"`, []string{"message_cache"}},
		{"schema-qualified", `DELETE FROM public.message_cache WHERE true`, []string{"message_cache"}},
		{"second in a FROM list", `SELECT 1 FROM cases c, message_cache m`, []string{"cases", "message_cache"}},
		{"after USING", `DELETE FROM cases USING message_cache m WHERE true`, []string{"cases", "message_cache"}},
		{"TRUNCATE without TABLE", `TRUNCATE message_cache`, []string{"message_cache"}},
		{"after ONLY", `UPDATE ONLY message_cache SET content = ''`, []string{"message_cache"}},
		{"prefix of another name", `SELECT last_number FROM case_counters`, []string{"case_counters"}},
		{"index name only", `CREATE INDEX cases_target_idx ON x (a)`, nil},
		{"prose", `copy the message_cache rows from cases`, nil},
		{"log message", "purge message_cache", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tablesIn(tt.sql, known); !slices.Equal(got, tt.want) {
				t.Errorf("tablesIn(%q) = %v, want %v", tt.sql, got, tt.want)
			}
		})
	}
}

func TestMigrationViolations(t *testing.T) {
	t.Parallel()
	known := map[string]string{"cases": "cases", "honeypot_hits": "antispam", "message_cache": "modlog"}
	tests := []struct {
		name, body string
		want       []string
	}{
		{"own table", "CREATE TABLE honeypot_hits (id BIGINT);\nDROP TABLE honeypot_hits;", nil},
		{"foreign key", "CREATE TABLE honeypot_hits (case_id BIGINT REFERENCES cases (id));", nil},
		{"comment", "-- one per cases row\nCREATE TABLE honeypot_hits (id BIGINT);", nil},
		{"other owner's table", "CREATE TABLE honeypot_hits (id BIGINT);\nALTER TABLE cases ADD COLUMN x INT;", []string{"cases"}},
		{"index on another table", "CREATE INDEX x_idx ON message_cache (channel_id);", []string{"message_cache"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := migrationViolations("antispam", tt.body, known); !slices.Equal(got, tt.want) {
				t.Errorf("violations = %v, want %v", got, tt.want)
			}
		})
	}
}
