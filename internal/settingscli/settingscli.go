// Package settingscli is `kei-kun settings`, the administrator's settings CLI (ADR 0004): show,
// set, reset and history of the stored settings groups. It edits groups through
// settings.Group's Load, Write and History, never seeds and installs nothing: a change applies
// when the bot restarts. cmd/kei-kun opens the database and describes the groups; this package
// parses the command line, runs it and prints the result.
package settingscli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/disgoorg/snowflake/v2"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/hazptr/kei-kun/internal/core"
	"github.com/hazptr/kei-kun/internal/settings"
)

// Usage is the command's usage text.
const Usage = `usage:
  kei-kun settings show [<group>]
  kei-kun settings set [--by <user ID>] <group> <key> <value> [<key> <value>...]
  kei-kun settings reset [--by <user ID>] <group> <key>...
  kei-kun settings history [--limit <n>] <group>
`

// Exit statuses of Run.
const (
	ExitOK = 0
	// ExitFailed: the command failed or was refused. A refusal, and any failure before or during
	// the write, writes nothing; only a failure to print the result can follow a saved change.
	ExitFailed = 1
	ExitUsage  = 2 // the command line doesn't parse, or names no group
)

const (
	// timeout bounds a command, opening the database included.
	timeout = time.Minute
	// historyLimit is how many versions history shows by default.
	historyLimit = 20
	// maxHistoryLimit is settings.Group.History's bound.
	maxHistoryLimit = 1000
	// RestartHint follows a change: the bot reads its settings at start.
	RestartHint = "Restart the bot to apply it: docker compose restart kei-kun"
	timeLayout  = "2006-01-02 15:04:05 UTC"
)

// Editor is what the CLI uses of a settings group (*settings.Group).
type Editor interface {
	Name() string
	Title() string
	Fields() []settings.FieldInfo
	Defaults() (map[string]json.RawMessage, error)
	Load(ctx context.Context) (settings.Doc, error)
	Write(ctx context.Context, a settings.Actor, p settings.Patch) (settings.Doc, error)
	History(ctx context.Context, before int64, limit int) ([]settings.Change, error)
}

// Open returns the groups to edit, in their order, and a function that releases what they use
// (the database pool). Run calls it once the command line parses.
type Open func(ctx context.Context) (eds []Editor, release func(), err error)

// request is a parsed command line.
type request struct {
	verb  string // show, set, reset, history
	group string // "" with show: every group
	pairs []keyValue
	keys  []string     // set's keys, in order, or reset's
	by    snowflake.ID // set, reset: the Discord user recorded as the author; 0 for none
	limit int          // history
}

type keyValue struct{ key, value string }

// Run runs `kei-kun settings args…` on the groups open returns and returns the exit status.
// Results go to out, failures to errOut.
func Run(ctx context.Context, args []string, open Open, out, errOut io.Writer) int {
	req, err := parseArgs(args)
	if errors.Is(err, flag.ErrHelp) {
		_, _ = io.WriteString(out, Usage) // the exit status is the result
		return ExitOK
	}
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "kei-kun settings: %v\n%s", err, Usage) // the exit status is the result
		return ExitUsage
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	eds, release, err := open(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "kei-kun settings: %v\n", err) // the exit status is the result
		return ExitFailed
	}
	defer release()
	if req.group != "" && findEditor(eds, req.group) == nil {
		_, _ = fmt.Fprintf(errOut, "kei-kun settings: unknown group %q; the groups are %s\n%s", // the exit status is the result
			req.group, strings.Join(names(eds), ", "), Usage)
		return ExitUsage
	}
	return run(ctx, req, eds, out, errOut)
}

func names(eds []Editor) []string {
	out := make([]string, len(eds))
	for i, ed := range eds {
		out[i] = ed.Name()
	}
	return out
}

// parseArgs parses the arguments after "settings". flag.ErrHelp asks for the usage; any other
// error is a usage error.
func parseArgs(args []string) (request, error) {
	if len(args) == 0 {
		return request{}, errors.New("missing subcommand")
	}
	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		return request{}, flag.ErrHelp
	}
	req := request{verb: args[0], limit: historyLimit}
	rest, err := parseFlags(&req, args[1:])
	if err != nil {
		return request{}, err
	}
	if err := parsePositional(&req, rest); err != nil {
		return request{}, err
	}
	return req, nil
}

// parseFlags reads req.verb's options, which come before the group, and returns the rest.
func parseFlags(req *request, args []string) ([]string, error) {
	fs := flag.NewFlagSet(req.verb, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var by string
	switch req.verb {
	case "show":
	case "set", "reset":
		fs.StringVar(&by, "by", "", "")
	case "history":
		fs.IntVar(&req.limit, "limit", historyLimit, "")
	default:
		return nil, fmt.Errorf("unknown subcommand %q", req.verb)
	}
	if err := fs.Parse(args); err != nil {
		return nil, fmt.Errorf("%s: %w", req.verb, err)
	}
	byGiven := false
	fs.Visit(func(f *flag.Flag) { byGiven = byGiven || f.Name == "by" })
	if byGiven {
		id, err := parseUserID(by)
		if err != nil {
			return nil, fmt.Errorf("--by: %w", err)
		}
		req.by = id
	}
	if req.limit < 1 || req.limit > maxHistoryLimit {
		return nil, fmt.Errorf("--limit %d: want 1 to %d", req.limit, maxHistoryLimit)
	}
	return fs.Args(), nil
}

// parseUserID reads a Discord user ID: decimal, 1 to math.MaxInt64 (the column's BIGINT),
// surrounding whitespace ignored.
func parseUserID(s string) (snowflake.ID, error) {
	n, err := strconv.ParseUint(strings.TrimSpace(s), 10, 64)
	if err != nil || n == 0 || n > math.MaxInt64 {
		return 0, fmt.Errorf("%q is not a Discord user ID", s)
	}
	return snowflake.ID(n), nil
}

// parsePositional reads the group and req.verb's keys and values.
func parsePositional(req *request, rest []string) error {
	switch req.verb {
	case "show":
		if len(rest) > 1 {
			return errors.New("show takes at most a group")
		}
		if len(rest) == 1 {
			req.group = rest[0]
		}
		return nil
	case "history":
		if len(rest) != 1 {
			return errors.New("history takes one group")
		}
		req.group = rest[0]
		return nil
	case "set":
		if len(rest) < 3 || len(rest)%2 == 0 {
			return errors.New("set takes a group, then a key and a value for each setting")
		}
		req.group = rest[0]
		for i := 1; i < len(rest); i += 2 {
			req.pairs = append(req.pairs, keyValue{key: rest[i], value: rest[i+1]})
			req.keys = append(req.keys, rest[i])
		}
	default: // reset
		if len(rest) < 2 {
			return errors.New("reset takes a group and at least one key")
		}
		req.group, req.keys = rest[0], rest[1:]
	}
	for i, k := range req.keys {
		if slices.Contains(req.keys[:i], k) {
			return fmt.Errorf("%s names %q twice", req.verb, k)
		}
	}
	return nil
}

// run runs req on the groups eds, which hold req.group.
func run(ctx context.Context, req request, eds []Editor, out, errOut io.Writer) int {
	p := &printer{w: out}
	var err error
	switch req.verb {
	case "show":
		err = showGroups(ctx, p, eds, req.group)
	case "set":
		err = setGroup(ctx, p, findEditor(eds, req.group), req)
	case "reset":
		err = resetGroup(ctx, p, findEditor(eds, req.group), req)
	default:
		err = historyGroup(ctx, p, findEditor(eds, req.group), req.limit)
	}
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "kei-kun settings: %s\n", failureText(err)) // the exit status is the result
		return ExitFailed
	}
	if p.err != nil {
		msg := "kei-kun settings: write output: %v\n"
		if req.verb == "set" || req.verb == "reset" {
			msg = "kei-kun settings: write output: %v (the change may have been saved; check with show)\n"
		}
		_, _ = fmt.Fprintf(errOut, msg, p.err) // the exit status is the result
		return ExitFailed
	}
	return ExitOK
}

func findEditor(eds []Editor, name string) Editor {
	for _, ed := range eds {
		if ed.Name() == name {
			return ed
		}
	}
	return nil
}

// errNoTables: the database has no settings tables, so the bot hasn't run its migrations.
var errNoTables = errors.New("the database has no settings yet: start the bot once")

// notStoredError is a group with no row: the bot seeds it on its first start.
type notStoredError struct{ group string }

func (e notStoredError) Error() string {
	return fmt.Sprintf("settings group %s isn't stored yet: start the bot once, it stores the group on its first start", e.group)
}

// refusedError is a change refused before or by Write; nothing was written.
type refusedError struct {
	group    string
	problems []string
}

func (e refusedError) Error() string {
	return fmt.Sprintf("refused, %s not changed: %s", e.group, strings.Join(e.problems, "; "))
}

// failureText is err as the CLI prints it: a refusal lists its problems one per line.
func failureText(err error) string {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "42P01" { // undefined_table
		err = errNoTables
	}
	var ref refusedError
	if errors.As(err, &ref) {
		return fmt.Sprintf("refused, %s not changed:\n  %s", ref.group, strings.Join(ref.problems, "\n  "))
	}
	return err.Error()
}

// writeFailure turns Write's refusals into the CLI's errors.
func writeFailure(group string, err error, cur settings.Doc) error {
	var ve settings.ValidationError
	switch {
	case errors.Is(err, settings.ErrConflict):
		return fmt.Errorf("%s changed since it was read (now version %d); nothing written, run the command again",
			group, cur.Version)
	case errors.Is(err, settings.ErrNotSeeded):
		return notStoredError{group: group}
	case errors.As(err, &ve):
		problems := make([]string, len(ve.Fields))
		for i, f := range ve.Fields {
			problems[i] = f.Error()
		}
		return refusedError{group: group, problems: problems}
	case errors.Is(err, settings.ErrUnknownKey):
		return refusedError{group: group, problems: strings.Split(err.Error(), "\n")}
	default:
		return err
	}
}

// loadStored loads ed's document, which must exist.
func loadStored(ctx context.Context, ed Editor) (settings.Doc, error) {
	doc, err := ed.Load(ctx)
	if err != nil {
		return settings.Doc{}, fmt.Errorf("load settings group %s: %w", ed.Name(), err)
	}
	if !doc.Exists {
		return settings.Doc{}, notStoredError{group: ed.Name()}
	}
	return doc, nil
}

// setGroup parses req's values and writes them over the version it just read.
func setGroup(ctx context.Context, p *printer, ed Editor, req request) error {
	fields := ed.Fields()
	values := make(map[string]json.RawMessage, len(req.pairs))
	var problems []string
	for _, kv := range req.pairs {
		f, ok := fieldByKey(fields, kv.key)
		if !ok {
			problems = append(problems, fmt.Sprintf("unknown setting %q; the keys are %s", kv.key, strings.Join(fieldKeys(fields), ", ")))
			continue
		}
		raw, err := settings.ParseText(f, kv.value)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		values[kv.key] = raw
	}
	if len(problems) > 0 {
		return refusedError{group: ed.Name(), problems: problems}
	}
	return write(ctx, p, ed, req.by, settings.Patch{Values: values})
}

// resetGroup removes req's keys from the document, so they take their defaults.
func resetGroup(ctx context.Context, p *printer, ed Editor, req request) error {
	return write(ctx, p, ed, req.by, settings.Patch{Reset: req.keys})
}

// write applies patch over the version it reads first, then reports what changed. Everything it
// needs is read before the write, so a failure after it can only be the output's.
func write(ctx context.Context, p *printer, ed Editor, by snowflake.ID, patch settings.Patch) error {
	defaults, err := ed.Defaults()
	if err != nil {
		return fmt.Errorf("defaults of settings group %s: %w", ed.Name(), err)
	}
	fields := ed.Fields()
	doc, err := loadStored(ctx, ed)
	if err != nil {
		return err
	}
	patch.BaseVersion = doc.Version
	after, err := ed.Write(ctx, settings.Actor{UserID: by, Via: settings.ViaCLI}, patch)
	if err != nil {
		return writeFailure(ed.Name(), err, after)
	}
	if after.Version == doc.Version {
		p.printf("%s unchanged (version %d)\n", ed.Name(), after.Version)
		return nil
	}
	p.printf("%s saved as version %d:\n", ed.Name(), after.Version)
	for _, key := range changedKeys(fields, doc.Values, after.Values) {
		f, known := fieldByKey(fields, key)
		raw, stored := after.Values[key]
		switch {
		case stored:
			text, _ := valueText(f, known, raw)
			p.printf("  %s = %s\n", key, text)
		case known:
			text, _ := valueText(f, true, defaults[key])
			p.printf("  %s reset to the default (%s)\n", key, text)
		default:
			p.printf("  %s removed\n", key)
		}
	}
	p.printf("%s\n", RestartHint)
	return nil
}

// changedKeys are the keys whose value differs between the documents before and after, or that
// only one holds: the fields' in their order, then the others sorted.
func changedKeys(fields []settings.FieldInfo, before, after map[string]json.RawMessage) []string {
	all := make(map[string]json.RawMessage, len(before)+len(after))
	maps.Copy(all, before)
	maps.Copy(all, after)
	var out []string
	for _, key := range append(fieldKeys(fields), unknownKeys(fields, all)...) {
		b, had := before[key]
		a, has := after[key]
		if had != has || had && !bytes.Equal(compactJSON(b), compactJSON(a)) {
			out = append(out, key)
		}
	}
	return out
}

// showGroups prints group, or every group when it is "".
func showGroups(ctx context.Context, p *printer, eds []Editor, group string) error {
	first := true
	for _, ed := range eds {
		if group != "" && ed.Name() != group {
			continue
		}
		if !first {
			p.printf("\n")
		}
		first = false
		if err := showGroup(ctx, p, ed); err != nil {
			return err
		}
	}
	return nil
}

// showGroup prints a group's header, one line per field (key, value, type, and whether it
// follows the default or has a problem), the stored keys no field knows, and its problems.
func showGroup(ctx context.Context, p *printer, ed Editor) error {
	doc, err := ed.Load(ctx)
	if err != nil {
		return fmt.Errorf("load settings group %s: %w", ed.Name(), err)
	}
	defaults, err := ed.Defaults()
	if err != nil {
		return fmt.Errorf("defaults of settings group %s: %w", ed.Name(), err)
	}
	last, ok, err := lastChange(ctx, ed, doc)
	if err != nil {
		return err
	}
	via := ""
	if ok {
		via = last.Via
	}
	p.printf("%s\n", showHeader(ed, doc, via))
	table, err := fieldTable(ed.Fields(), doc, defaults)
	if err != nil {
		return fmt.Errorf("format settings group %s: %w", ed.Name(), err)
	}
	for line := range strings.Lines(table) {
		p.printf("%s\n", strings.TrimRight(line, " \n"))
	}
	if len(doc.Problems) > 0 {
		p.printf("  invalid: the modules using it stay down until it is fixed and the bot restarted\n")
		for _, pr := range doc.Problems {
			p.printf("    %s\n", pr.Error())
		}
	}
	return nil
}

// lastChange is the audit row of doc's version, for its via; false when doc isn't stored (or a
// write came between the two reads).
func lastChange(ctx context.Context, ed Editor, doc settings.Doc) (settings.Change, bool, error) {
	if !doc.Exists {
		return settings.Change{}, false, nil
	}
	hist, err := ed.History(ctx, 0, 1)
	if err != nil {
		return settings.Change{}, false, fmt.Errorf("history of settings group %s: %w", ed.Name(), err)
	}
	if len(hist) == 1 && hist[0].Version == doc.Version {
		return hist[0], true, nil
	}
	return settings.Change{}, false, nil
}

// fieldTable is show's table: a row per field (key, value, type, and "invalid" when it has a
// problem, else "default" when the document doesn't hold it), then the keys no field knows.
func fieldTable(fields []settings.FieldInfo, doc settings.Doc, defaults map[string]json.RawMessage) (string, error) {
	var table bytes.Buffer
	tw := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	for i := range fields {
		f := fields[i]
		raw, stored := doc.Values[f.Key]
		note := ""
		if !stored || !doc.Exists {
			raw, note = defaults[f.Key], "default"
		}
		text, ok := valueText(f, true, raw)
		if !ok || slices.ContainsFunc(doc.Problems, func(pr core.FieldError) bool { return pr.Field == f.Key }) {
			note = "invalid"
		}
		_, _ = fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", f.Key, text, kindText(f), note) // a bytes.Buffer
	}
	for _, key := range unknownKeys(fields, doc.Values) {
		_, _ = fmt.Fprintf(tw, "  %s\t%s\t\tunknown key\n", key, compactJSON(doc.Values[key])) // a bytes.Buffer
	}
	if err := tw.Flush(); err != nil {
		return "", fmt.Errorf("flush table: %w", err)
	}
	return table.String(), nil
}

// showHeader is show's first line for a group; via is how its version was written, if known.
func showHeader(ed Editor, doc settings.Doc, via string) string {
	head := ed.Name() + " (" + ed.Title() + "): "
	if !doc.Exists {
		return head + "not stored yet, the bot stores it on its first start; the defaults:"
	}
	head += fmt.Sprintf("version %d, ", doc.Version)
	if via != "" {
		head += via + " "
	}
	if doc.UpdatedBy != 0 {
		head += "by " + doc.UpdatedBy.String() + " "
	}
	return head + "at " + doc.UpdatedAt.UTC().Format(timeLayout)
}

// historyGroup prints up to limit versions of the group, newest first, each with the keys it
// changed.
func historyGroup(ctx context.Context, p *printer, ed Editor, limit int) error {
	changes, err := ed.History(ctx, 0, limit)
	if err != nil {
		return fmt.Errorf("history of settings group %s: %w", ed.Name(), err)
	}
	if len(changes) == 0 {
		p.printf("%s (%s): not stored yet, the bot stores it on its first start\n", ed.Name(), ed.Title())
		return nil
	}
	fields := ed.Fields()
	for _, c := range changes {
		p.printf("version %d, %s", c.Version, c.Via)
		if c.ActorID != 0 {
			p.printf(" by %s", c.ActorID)
		}
		p.printf(" at %s\n", c.At.UTC().Format(timeLayout))
		for _, line := range changeLines(fields, c) {
			p.printf("  %s\n", line)
		}
	}
	if older := changes[len(changes)-1].Version - 1; older > 0 {
		p.printf("(%d older; --limit shows more)\n", older)
	}
	return nil
}

// changeLines describes what c changed, key by key (changedKeys' order); the seed (no Before)
// lists what it stored.
func changeLines(fields []settings.FieldInfo, c settings.Change) []string {
	var lines []string
	if c.Before == nil {
		for _, key := range changedKeys(fields, nil, c.After) {
			f, known := fieldByKey(fields, key)
			text, _ := valueText(f, known, c.After[key])
			lines = append(lines, key+" = "+text)
		}
		return lines
	}
	for _, key := range changedKeys(fields, c.Before, c.After) {
		f, known := fieldByKey(fields, key)
		before, had := c.Before[key]
		after, has := c.After[key]
		lines = append(lines, key+": "+sideText(f, known, before, had)+" -> "+sideText(f, known, after, has))
	}
	return lines
}

func sideText(f settings.FieldInfo, known bool, raw json.RawMessage, stored bool) string {
	if !stored {
		return "(default)"
	}
	text, _ := valueText(f, known, raw)
	return text
}

// valueText is a document value as set takes it on a shell's command line (FormatText's text,
// shell-quoted); false with the raw JSON when it doesn't decode for f. A key no field knows is
// its raw JSON.
func valueText(f settings.FieldInfo, known bool, raw json.RawMessage) (string, bool) {
	if !known {
		return string(compactJSON(raw)), true
	}
	text, err := settings.FormatText(f, raw)
	if err != nil {
		return string(compactJSON(raw)), false
	}
	return shellQuote(text), true
}

// shellQuote is s as one shell word that reads back as s: bare when it holds only characters
// no shell treats specially, in $'…' (bash, zsh and POSIX.1-2024 sh) when it holds a newline or
// a tab, so it stays on one line, else in single quotes. "" is ”.
func shellQuote(s string) string {
	if s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("_-.,:/@%+=", r)
	}) {
		return s
	}
	if strings.ContainsAny(s, "\n\t") {
		r := strings.NewReplacer(`\`, `\\`, `'`, `\'`, "\n", `\n`, "\t", `\t`)
		return "$'" + r.Replace(s) + "'"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// kindText is a field's type: its kind, or an enum's values.
func kindText(f settings.FieldInfo) string {
	if f.Kind != settings.KindEnum {
		return string(f.Kind)
	}
	values := make([]string, len(f.Choices))
	for i, c := range f.Choices {
		values[i] = c.Value
	}
	return strings.Join(values, "|")
}

func fieldByKey(fields []settings.FieldInfo, key string) (settings.FieldInfo, bool) {
	for i := range fields {
		if fields[i].Key == key {
			return fields[i], true
		}
	}
	return settings.FieldInfo{}, false
}

func fieldKeys(fields []settings.FieldInfo) []string {
	keys := make([]string, len(fields))
	for i := range fields {
		keys[i] = fields[i].Key
	}
	return keys
}

// unknownKeys are doc's keys no field has, sorted.
func unknownKeys(fields []settings.FieldInfo, doc map[string]json.RawMessage) []string {
	var out []string
	for _, key := range slices.Sorted(maps.Keys(doc)) {
		if _, ok := fieldByKey(fields, key); !ok {
			out = append(out, key)
		}
	}
	return out
}

// compactJSON is raw without insignificant whitespace; raw itself if it isn't valid JSON.
func compactJSON(raw json.RawMessage) []byte {
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return raw
	}
	return b.Bytes()
}

// printer writes to w and keeps the first error; later writes do nothing.
type printer struct {
	w   io.Writer
	err error
}

func (p *printer) printf(format string, args ...any) {
	if p.err == nil {
		_, p.err = fmt.Fprintf(p.w, format, args...)
	}
}
