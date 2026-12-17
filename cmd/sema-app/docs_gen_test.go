package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

// The docs site's reference pages are generated from the code by this test. Run it with
// -update-docs to rewrite docs-site/src/generated; without the flag it fails when the
// checked-in files are stale.
var updateDocs = flag.Bool("update-docs", false, "rewrite the docs site's generated reference files")

const generatedDocs = "../../docs-site/src/generated"

func TestDocsReferenceInSync(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the CLI")
	}
	files := map[string]any{
		"cli.json":     cliReference(t),
		"appspec.json": appSpecReference(t),
		"errors.json": map[string]any{
			"api":             apiErrorReference(),
			"import_failures": importFailureReference(),
			"exit_codes":      cliExitCodeTable,
		},
	}
	for name, value := range files {
		raw, err := json.MarshalIndent(value, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		raw = append(raw, '\n')
		path := filepath.Join(generatedDocs, name)
		if *updateDocs {
			if err := os.MkdirAll(generatedDocs, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		existing, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(existing, raw) {
			t.Errorf("%s is stale; run: go test ./cmd/sema-app -run TestDocsReferenceInSync -update-docs", path)
		}
	}
}

type cliFlagDoc struct {
	Name    string `json:"name"`
	Type    string `json:"type,omitempty"`
	Usage   string `json:"usage"`
	Default string `json:"default,omitempty"`
}

type cliActionDoc struct {
	Name  string       `json:"name"`
	Usage string       `json:"usage,omitempty"`
	Flags []cliFlagDoc `json:"flags"`
}

type cliCommandDoc struct {
	Name    string         `json:"name"`
	Summary string         `json:"summary"`
	Usage   string         `json:"usage,omitempty"`
	Flags   []cliFlagDoc   `json:"flags,omitempty"`
	Actions []cliActionDoc `json:"actions,omitempty"`
}

// cliReference asks the built binary for each customer command's and action's --help, so
// the reference shows exactly the flags the CLI accepts.
func cliReference(t *testing.T) []cliCommandDoc {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "sema-app")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	var docs []cliCommandDoc
	for _, c := range cliCommands {
		if c.operator || c.name == "help" {
			continue
		}
		doc := cliCommandDoc{Name: c.name, Summary: c.summary}
		if c.actions == "" || c.name == "completion" {
			doc.Usage, doc.Flags = helpOf(t, bin, c.name)
		}
		if c.name == "completion" {
			doc.Usage = "sema-app completion bash|zsh|fish"
		} else {
			for _, action := range strings.Fields(c.actions) {
				usage, flags := helpOf(t, bin, c.name, action)
				doc.Actions = append(doc.Actions, cliActionDoc{Name: action, Usage: usage, Flags: flags})
			}
		}
		docs = append(docs, doc)
	}
	return docs
}

var flagLine = regexp.MustCompile(`^  -([A-Za-z0-9-]+)(?: (\S+))?$`)
var defaultSuffix = regexp.MustCompile(` \(default (.*)\)$`)

// helpOf runs `sema-app ARGS --help` without credentials or a terminal and parses the
// flag package's listing. The binary's own environment is cleared so local settings never
// leak into the reference.
func helpOf(t *testing.T, bin string, args ...string) (string, []cliFlagDoc) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*1e9)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, append(args, "--help")...)
	cmd.Env = []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "NO_COLOR=1"}
	out, _ := cmd.CombinedOutput()
	var usage string
	var flags []cliFlagDoc
	lines := strings.Split(string(out), "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if strings.HasPrefix(line, "Usage") && usage == "" {
			usage = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(line, "Usage:"), "Usage of"), ":"))
			continue
		}
		m := flagLine.FindStringSubmatch(line)
		if m == nil {
			// A flag the parser cannot read would vanish from the reference: often a usage
			// string with backquotes, which the flag package turns into the value name.
			if strings.HasPrefix(line, "  -") {
				t.Errorf("sema-app %s --help: unreadable flag line %q", strings.Join(args, " "), line)
			}
			continue
		}
		f := cliFlagDoc{Name: m[1], Type: m[2]}
		var text []string
		for i+1 < len(lines) && strings.HasPrefix(lines[i+1], "    \t") {
			i++
			text = append(text, strings.TrimSpace(lines[i]))
		}
		usageText := strings.Join(text, " ")
		if d := defaultSuffix.FindStringSubmatch(usageText); d != nil {
			f.Default = strings.Trim(d[1], `"`)
			usageText = strings.TrimSuffix(usageText, d[0])
		}
		f.Usage = usageText
		flags = append(flags, f)
	}
	if usage == "" {
		usage = "sema-app " + strings.Join(args, " ")
	}
	return usage, flags
}

type specFieldDoc struct {
	Path    string `json:"path"`
	Type    string `json:"type"`
	Doc     string `json:"doc,omitempty"`
	Default any    `json:"default,omitempty"`
}

// appSpecReference lists every app.json field from appspec.Spec's JSON tags with its Go
// doc comment (which states the limits Validate enforces) and the default Parse fills in
// when the field is omitted.
func appSpecReference(t *testing.T) map[string]any {
	t.Helper()
	comments := appSpecSource(t)
	example, err := os.ReadFile("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := appspec.Parse(example)
	if err != nil {
		t.Fatal(err)
	}
	defaults := specDefaults(t)
	var fields []specFieldDoc
	walkSpec(reflect.TypeOf(spec), "", comments, defaults, &fields)
	return map[string]any{"fields": fields, "example": json.RawMessage(compactJSON(t, example))}
}

func compactJSON(t *testing.T, raw []byte) []byte {
	var out bytes.Buffer
	if err := json.Indent(&out, bytes.TrimSpace(raw), "", "  "); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// specDefaults parses the smallest spec the echo example allows and reads back what Parse
// filled in, so a default shown is the one the platform really applies.
func specDefaults(t *testing.T) map[string]any {
	t.Helper()
	raw, _ := os.ReadFile("../../apps/examples/echo.json")
	var full map[string]any
	if err := json.Unmarshal(raw, &full); err != nil {
		t.Fatal(err)
	}
	defaults := map[string]any{}
	for _, key := range []string{"path", "sessions_per_replica", "recycle"} {
		trimmed := map[string]any{}
		for k, v := range full {
			if k != key {
				trimmed[k] = v
			}
		}
		data, _ := json.Marshal(trimmed)
		spec, err := appspec.Parse(data)
		if err != nil {
			continue
		}
		parsed, _ := json.Marshal(spec)
		var back map[string]any
		_ = json.Unmarshal(parsed, &back)
		if v, ok := back[key]; ok {
			defaults[key] = v
		}
	}
	return defaults
}

func walkSpec(typ reflect.Type, prefix string, comments map[string]string, defaults map[string]any, out *[]specFieldDoc) {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		tag := strings.Split(f.Tag.Get("json"), ",")[0]
		if tag == "-" || !f.IsExported() {
			continue
		}
		if f.Anonymous && tag == "" {
			walkSpec(f.Type, prefix, comments, defaults, out)
			continue
		}
		if tag == "" {
			tag = f.Name
		}
		path := tag
		if prefix != "" {
			path = prefix + "." + tag
		}
		elem := f.Type
		for elem.Kind() == reflect.Pointer {
			elem = elem.Elem()
		}
		doc := specFieldDoc{Path: path, Type: jsonType(f.Type), Doc: comments[typ.Name()+"."+f.Name]}
		if prefix == "" {
			doc.Default = defaults[tag]
		}
		*out = append(*out, doc)
		switch {
		case elem.Kind() == reflect.Struct && elem.PkgPath() == typ.PkgPath():
			walkSpec(elem, path, comments, defaults, out)
		case (elem.Kind() == reflect.Slice) && elem.Elem().Kind() == reflect.Struct && elem.Elem().PkgPath() == typ.PkgPath():
			walkSpec(elem.Elem(), path+"[]", comments, defaults, out)
		}
	}
}

func jsonType(typ reflect.Type) string {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch typ.Kind() {
	case reflect.String:
		return "string"
	case reflect.Bool:
		return "boolean"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "integer"
	case reflect.Float32, reflect.Float64:
		return "number"
	case reflect.Slice, reflect.Array:
		if typ.Elem().Kind() == reflect.Uint8 {
			return "string (base64)" // encoding/json reads []byte as base64
		}
		return jsonType(typ.Elem()) + "[]"
	case reflect.Map:
		return "object"
	case reflect.Struct:
		return "object"
	}
	return typ.Kind().String()
}

// appSpecSource reads pkg/appspec's struct field comments.
func appSpecSource(t *testing.T) map[string]string {
	t.Helper()
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, "../../pkg/appspec", func(fi os.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	comments := map[string]string{}
	for _, pkg := range pkgs {
		for _, file := range pkg.Files {
			ast.Inspect(file, func(n ast.Node) bool {
				spec, ok := n.(*ast.TypeSpec)
				if !ok {
					return true
				}
				if st, ok := spec.Type.(*ast.StructType); ok {
					for _, field := range st.Fields.List {
						text := strings.Join(strings.Fields(field.Doc.Text()+" "+field.Comment.Text()), " ")
						for _, name := range field.Names {
							if text != "" {
								comments[spec.Name.Name+"."+name.Name] = text
							}
						}
					}
				}
				return false
			})
		}
	}
	return comments
}

type apiErrorDoc struct {
	appapi.ErrorCode
	Anchor string `json:"anchor"`
}

func apiErrorReference() []apiErrorDoc {
	docs := make([]apiErrorDoc, 0, len(appapi.ErrorCodes))
	for _, c := range appapi.ErrorCodes {
		docs = append(docs, apiErrorDoc{ErrorCode: c, Anchor: strings.TrimPrefix(c.Docs(), "errors#")})
	}
	return docs
}

type importFailureDoc struct {
	appartifact.ImportFailure
	Anchor string `json:"anchor"`
}

func importFailureReference() []importFailureDoc {
	docs := make([]importFailureDoc, 0, len(appartifact.ImportFailures))
	for _, f := range appartifact.ImportFailures {
		docs = append(docs, importFailureDoc{ImportFailure: f, Anchor: strings.TrimPrefix(f.Docs(), "errors#")})
	}
	return docs
}

// Import failure codes share the error page with API codes, so their anchors must not collide,
// and the CLI's link must land on the entry the page renders.
func TestImportFailureDocsAnchorsAreDistinct(t *testing.T) {
	api := map[string]bool{}
	for _, c := range appapi.ErrorCodes {
		api[c.Code] = true
	}
	for _, f := range appartifact.ImportFailures {
		if api[f.Code] {
			t.Errorf("%s is both an API error code and an import failure code", f.Code)
		}
		if got, want := errorDocsURL(f.Code), docsOrigin+"/"+f.Docs(); got != want || !apiErrorCode.MatchString(f.Code) {
			t.Errorf("%s: CLI links %s, docs slug is %s", f.Code, got, want)
		}
	}
}

// The exit-code table must say what cliExitCode does.
func TestExitCodeTableMatchesCLIExitCode(t *testing.T) {
	cases := map[int]error{
		0: nil, 1: errors.New("other"), 2: usageError("bad flag"), 3: errNoCLICredential,
		4: cliHTTPError{status: http.StatusTooManyRequests}, 5: context.DeadlineExceeded, 130: context.Canceled,
	}
	if len(cases) != len(cliExitCodeTable) {
		t.Fatalf("table has %d rows, cases %d", len(cliExitCodeTable), len(cases))
	}
	for _, row := range cliExitCodeTable {
		err, ok := cases[row.Code]
		if !ok {
			t.Errorf("no case for exit %d", row.Code)
			continue
		}
		if got := cliExitCode(err); got != row.Code {
			t.Errorf("exit %d (%s): cliExitCode gives %d", row.Code, row.Meaning, got)
		}
	}
	if got := cliExitCode(cliHTTPError{status: http.StatusForbidden}); got != 3 {
		t.Errorf("403 gives %d", got)
	}
}

// The CLI's error links must land on the entries the error reference renders.
func TestErrorDocsURLMatchesAPISlugs(t *testing.T) {
	for _, c := range appapi.ErrorCodes {
		if got, want := errorDocsURL(c.Code), docsOrigin+"/"+c.Docs(); got != want {
			t.Errorf("%s: CLI links %s, API slug is %s", c.Code, got, want)
		}
	}
}
