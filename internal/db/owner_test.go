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
// A package's SQL is its query files (internal/<package>/queries.sql, which sqlc generates
// code from, ADR 0005) and the string literals of its Go files, generated ones included.
// Everything under internal/<package>/ counts as that package, so its generated sub-package is
// its own. A query file is SQL throughout, apart from its comments (outside quotes), which are
// prose; a Go string literal counts as SQL when it holds an upper-case SQL keyword. In either,
// any known table name standing as a whole word counts as a use, however it is written (quoted,
// schema-qualified, in a list, after USING or ONLY). SQL assembled by concatenation
// ("FROM " + table) is out of reach and left to review.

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
	return tablesNamed(s, known)
}

// stripComments removes the -- comments of SQL, leaving -- inside quotes ('--', "a--b").
func stripComments(sql string) string {
	var b strings.Builder
	var quote byte
	for i := 0; i < len(sql); i++ {
		c := sql[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0 // a doubled quote reopens at once, which is the same
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '-' && i+1 < len(sql) && sql[i+1] == '-':
			for i < len(sql) && sql[i] != '\n' {
				i++
			}
			if i < len(sql) {
				b.WriteByte('\n')
			}
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// tablesNamed returns the known tables s names as whole words, sorted.
func tablesNamed(s string, known map[string]string) []string {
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

// sqlTables returns, per package under root (the first directory below it), the known tables
// its query files and its hand-written non-test Go string literals name, and which of them the
// query files name.
func sqlTables(tb testing.TB, root string, known map[string]string) (all, files map[string]map[string]bool) {
	tb.Helper()
	all, files = map[string]map[string]bool{}, map[string]map[string]bool{}
	add := func(m map[string]map[string]bool, pkg string, tables []string) {
		for _, table := range tables {
			if m[pkg] == nil {
				m[pkg] = map[string]bool{}
			}
			m[pkg][table] = true
		}
	}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		pkg, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
		switch {
		case strings.HasSuffix(path, ".sql") && !strings.Contains(filepath.ToSlash(path), "/migrations/"):
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			tables := tablesNamed(stripComments(string(b)), known)
			add(all, pkg, tables)
			add(files, pkg, tables)
		case strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go"):
			tables, err := goTables(path, known)
			if err != nil {
				return err
			}
			add(all, pkg, tables)
		}
		return nil
	})
	if err != nil {
		tb.Fatalf("walk %s: %v", root, err)
	}
	return all, files
}

// goTables returns the known tables the string literals of a Go file name.
func goTables(path string, known map[string]string) ([]string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		if s, err := strconv.Unquote(lit.Value); err == nil {
			out = append(out, tablesIn(s, known)...)
		}
		return true
	})
	return out, nil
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
	used, files := sqlTables(t, "../../internal", owners)
	cmdUsed, _ := sqlTables(t, "../../cmd", owners)
	for pkg, tables := range cmdUsed {
		used["cmd/"+pkg] = tables
	}
	for pkg, tables := range used {
		for table := range tables {
			if owners[table] != pkg {
				t.Errorf("package %s uses table %s, owned by %s", pkg, table, owners[table])
			}
		}
	}
	// The scan must see the query files that exist, or it would pass vacuously.
	for pkg, table := range map[string]string{"modlog": "message_cache", "antispam": "honeypot_hits", "cases": "cases"} {
		if !files[pkg][table] {
			t.Errorf("found no query of %s on %s in its queries.sql; is the scan broken?", pkg, table)
		}
	}
}

// sqlcConfigLine is a "queries:" or "out:" setting of sqlc.yaml, after comments are removed.
var sqlcConfigLine = regexp.MustCompile(`^\s*(?:-\s+)?(queries|out):\s*(\S+)\s*$`)

// readSQLCConfig returns the query files and output directories sqlc.yaml lists.
func readSQLCConfig(tb testing.TB, path string) (queryFiles, outs map[string]bool) {
	tb.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		tb.Fatal(err)
	}
	queryFiles, outs = map[string]bool{}, map[string]bool{}
	for line := range strings.Lines(string(b)) {
		line, _, _ = strings.Cut(line, "#")
		m := sqlcConfigLine.FindStringSubmatch(line)
		switch {
		case m == nil:
		case m[1] == "queries":
			queryFiles[m[2]] = true
		default:
			outs[m[2]] = true
		}
	}
	return queryFiles, outs
}

// sqlFiles returns the .sql files under the repository's internal and cmd directories, outside
// the migrations, relative to the repository root.
func sqlFiles(tb testing.TB, repo string) []string {
	tb.Helper()
	var out []string
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(repo, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".sql") {
				return err
			}
			rel, err := filepath.Rel(repo, path)
			if err != nil {
				return err
			}
			if rel = filepath.ToSlash(rel); !strings.HasPrefix(rel, "internal/db/migrations/") {
				out = append(out, rel)
			}
			return nil
		})
		if err != nil {
			tb.Fatalf("walk %s: %v", dir, err)
		}
	}
	return out
}

// TestQueryFilesGenerated fails for SQL that sqlc doesn't generate from, or generated code it
// doesn't produce, the cases the stale-code check (sqlc diff) can't see: a .sql file outside the
// migrations that isn't a queries.sql listed in sqlc.yaml with its output directory, and a
// generated directory that isn't listed or holds anything but sqlc's three files.
func TestQueryFilesGenerated(t *testing.T) {
	t.Parallel()
	const repo = "../.."
	queryFiles, outs := readSQLCConfig(t, filepath.Join(repo, "sqlc.yaml"))
	files := sqlFiles(t, repo)
	if len(files) == 0 {
		t.Fatal("found no query files; is the walk broken?")
	}
	for _, f := range files {
		dir := filepath.ToSlash(filepath.Dir(f))
		switch {
		case filepath.Base(f) != "queries.sql":
			t.Errorf("%s: query files are named queries.sql", f)
		case !queryFiles[f]:
			t.Errorf("%s isn't in sqlc.yaml", f)
		case !outs[dir+"/internal/queries"]:
			t.Errorf("sqlc.yaml has no out: %s/internal/queries", dir)
		}
	}
	gen, err := filepath.Glob(filepath.Join(repo, "internal", "*", "internal", "queries"))
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range gen {
		rel, err := filepath.Rel(repo, dir)
		if err != nil {
			t.Fatal(err)
		}
		if rel = filepath.ToSlash(rel); !outs[rel] {
			t.Errorf("%s is no out: in sqlc.yaml", rel)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if want := []string{"db.go", "models.go", "queries.sql.go"}; !slices.Equal(names, want) {
			t.Errorf("%s holds %v, want exactly %v", rel, names, want)
		}
	}
}

// TestSQLTables pins what the scan reads and whom it charges: query files (in any case, minus
// comments, not quoted "--") and Go string literals (with an upper-case keyword) of a package and
// its sub-packages, generated ones included, but not migrations or tests.
func TestSQLTables(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write := func(path, body string) {
		t.Helper()
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("alpha/queries.sql", "-- name: X :one\n-- not tags: a comment\nSELECT 1 FROM cases;\n"+
		"-- name: Y :one\nselect '--' from level_roles; -- not xp\n")
	write("alpha/alpha.go", "package alpha\n\nconst q = `DELETE FROM tags`\n")
	write("alpha/alpha_test.go", "package alpha\n\nconst t = `SELECT 1 FROM xp`\n")
	write("alpha/internal/queries/queries.sql.go",
		"// Code generated by sqlc. DO NOT EDIT.\n\npackage queries\n\nconst q = `SELECT 1 FROM stickies`\n")
	write("alpha/internal/extra/extra.go", "package extra\n\nconst q = `UPDATE autoresponses SET x = 1`\n")
	write("gamma/gamma.go", "package gamma\n\nconst q = `lower case select from xp`\n")
	write("beta/migrations/00001_x.sql", "-- owner: beta\nCREATE TABLE autoresponses (id BIGINT);\n")
	known := map[string]string{
		"cases": "", "tags": "", "xp": "", "stickies": "", "autoresponses": "", "level_roles": "",
	}

	all, files := sqlTables(t, root, known)

	got := func(m map[string]map[string]bool) []string {
		var out []string
		for pkg, tables := range m {
			for table := range tables {
				out = append(out, pkg+":"+table)
			}
		}
		slices.Sort(out)
		return out
	}
	want := []string{"alpha:autoresponses", "alpha:cases", "alpha:level_roles", "alpha:stickies", "alpha:tags"}
	if !slices.Equal(got(all), want) {
		t.Errorf("all = %v, want %v", got(all), want)
	}
	if want := []string{"alpha:cases", "alpha:level_roles"}; !slices.Equal(got(files), want) {
		t.Errorf("files = %v, want %v", got(files), want)
	}
}

func TestStripComments(t *testing.T) {
	t.Parallel()
	known := map[string]string{"cases": "cases", "xp": "levels"}
	tests := []struct {
		name, sql string
		want      []string
	}{
		{"dashes in a string", `SELECT '--' FROM cases`, []string{"cases"}},
		{"dashes in an identifier", `SELECT "a--b" FROM cases`, []string{"cases"}},
		{"comment line", "-- xp\nSELECT 1 FROM cases", []string{"cases"}},
		{"trailing comment", "SELECT 1 FROM cases -- not xp\n", []string{"cases"}},
		{"after a doubled quote", `SELECT 'it''s' FROM cases -- xp`, []string{"cases"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tablesNamed(stripComments(tt.sql), known); !slices.Equal(got, tt.want) {
				t.Errorf("tables of %q = %v, want %v", tt.sql, got, tt.want)
			}
		})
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
