package plexon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The vectors under testdata/schemacheck and testdata/schematexts are shared
// with the other client libraries, which read the same bytes.

type vectorProblem struct {
	Path    string `json:"path"`
	Keyword string `json:"keyword"`
}

type schemaVector struct {
	Name     string          `json:"name"`
	Schema   json.RawMessage `json:"schema"`
	Text     string          `json:"text"`
	Valid    *bool           `json:"valid"`
	Problems []vectorProblem `json:"problems"`
}

func readJSONFile(t *testing.T, path string, v any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func vectorFiles(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("testdata", "schemacheck", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no vector files under testdata/schemacheck")
	}
	return files
}

func problemsJSON(ps []vectorProblem) string {
	if ps == nil {
		ps = []vectorProblem{}
	}
	b, _ := json.Marshal(ps)
	return string(b)
}

func TestSchemaVectors(t *testing.T) {
	for _, file := range vectorFiles(t) {
		var vs []schemaVector
		readJSONFile(t, file, &vs)
		base := filepath.Base(file)
		for _, v := range vs {
			t.Run(base+": "+v.Name, func(t *testing.T) {
				s, err := compileSchema(v.Schema)
				if err != nil {
					t.Fatalf("vector %q in %s: compile: %v", v.Name, base, err)
				}
				got := s.check(readDocument(v.Text))
				gotPs := make([]vectorProblem, len(got))
				for i, p := range got {
					gotPs[i] = vectorProblem{p.Path, p.Keyword}
				}
				if v.Valid == nil {
					t.Fatalf("vector %q in %s has no valid flag", v.Name, base)
				}
				if valid := len(got) == 0; valid != *v.Valid {
					t.Errorf("vector %q in %s: valid is %v, want %v; problems %v", v.Name, base, valid, *v.Valid, got)
				}
				if !slices.Equal(gotPs, v.Problems) {
					t.Errorf("problems of %q in %s: got %s, want %s", v.Name, base, problemsJSON(gotPs), problemsJSON(v.Problems))
				}
			})
		}
	}
}

func TestSchemaVectorFiles(t *testing.T) {
	seen := map[string]string{}
	for _, file := range vectorFiles(t) {
		var vs []schemaVector
		readJSONFile(t, file, &vs)
		if len(vs) == 0 {
			t.Errorf("%s holds no vectors", file)
		}
		for _, v := range vs {
			if v.Name == "" {
				t.Errorf("%s: a vector has no name", file)
			}
			if other, ok := seen[v.Name]; ok {
				t.Errorf("vector name %q is in %s and %s", v.Name, other, file)
			}
			seen[v.Name] = file
			if v.Valid == nil || v.Problems == nil {
				t.Errorf("%s: vector %q misses valid or problems", file, v.Name)
			} else if *v.Valid != (len(v.Problems) == 0) {
				t.Errorf("%s: vector %q: valid %v with %d problems", file, v.Name, *v.Valid, len(v.Problems))
			}
		}
	}
}

func TestSchemaRefusalTexts(t *testing.T) {
	var vs []struct {
		Name    string          `json:"name"`
		Schema  json.RawMessage `json:"schema"`
		Message string          `json:"message"`
	}
	readJSONFile(t, filepath.Join("testdata", "schematexts", "refused.json"), &vs)
	if len(vs) == 0 {
		t.Fatal("refused.json holds no vectors")
	}
	for _, v := range vs {
		t.Run(v.Name, func(t *testing.T) {
			s, err := compileSchema(v.Schema)
			if err == nil {
				t.Fatalf("compiled (%v), want the refusal %q", s != nil, v.Message)
			}
			if !errors.Is(err, ErrUnsupportedSchema) {
				t.Errorf("errors.Is(err, ErrUnsupportedSchema) is false for %v", err)
			}
			var r *schemaRefusal
			if !errors.As(err, &r) {
				t.Errorf("the error is a %T, want a *schemaRefusal", err)
			}
			if err.Error() != v.Message {
				t.Errorf("refusal\n got: %s\nwant: %s", err.Error(), v.Message)
			}
		})
	}
}

func TestSchemaProblemTexts(t *testing.T) {
	var vs []struct {
		Name     string          `json:"name"`
		Schema   json.RawMessage `json:"schema"`
		Text     string          `json:"text"`
		Problems []SchemaProblem `json:"problems"`
	}
	readJSONFile(t, filepath.Join("testdata", "schematexts", "problems.json"), &vs)
	if len(vs) == 0 {
		t.Fatal("problems.json holds no vectors")
	}
	for _, v := range vs {
		t.Run(v.Name, func(t *testing.T) {
			s, err := compileSchema(v.Schema)
			if err != nil {
				t.Fatalf("compile: %v", err)
			}
			if got := s.check(readDocument(v.Text)); !slices.Equal(got, v.Problems) {
				t.Errorf("problems\n got: %+v\nwant: %+v", got, v.Problems)
			}
		})
	}
}

func TestSchemaRepairText(t *testing.T) {
	var vs []struct {
		Name     string          `json:"name"`
		Answer   string          `json:"answer"`
		Problems []SchemaProblem `json:"problems"`
		Message  string          `json:"message"`
	}
	readJSONFile(t, filepath.Join("testdata", "schematexts", "repair.json"), &vs)
	if len(vs) == 0 {
		t.Fatal("repair.json holds no vectors")
	}
	for _, v := range vs {
		if got := repairText(v.Problems); got != v.Message {
			t.Errorf("%s:\n got: %s\nwant: %s", v.Name, got, v.Message)
		}
	}
}

func TestSchemaProblemString(t *testing.T) {
	for _, tc := range []struct {
		p    SchemaProblem
		want string
	}{
		{SchemaProblem{Path: "", Keyword: "required", Message: `missing required property "eta_days"`}, `(root): missing required property "eta_days"`},
		{SchemaProblem{Path: "/items/0/qty", Keyword: "type", Message: "expected integer, got string"}, "/items/0/qty: expected integer, got string"},
	} {
		if got := tc.p.String(); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

func TestReadDocument(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"neither", ` {"a":1} `, `{"a":1}`},
		{"fence", "```json\n{\"a\":1}\n```", `{"a":1}`},
		{"fence without a language", "```\n {\"a\":1} \n```", `{"a":1}`},
		{"fence with CRLF", "```json\r\n{\"a\":1}\r\n```\r\n", `{"a":1}`},
		{"marker", "<final>true</final>\n{\"a\":1}", `{"a":1}`},
		{"false marker", "<final>false</final>{\"a\":1}", `{"a":1}`},
		{"marker and fence", "\n<final>true</final>\n```json\n{\"a\":1}\n```\n", `{"a":1}`},
		{"marker alone", "<final>true</final>", ""},
		{"empty", "", ""},
		{"white space only", " \t\r\n", ""},
		{"empty fence", "```json\n```", ""},
		{"text before a fence", "Here:\n```json\n{}\n```", "Here:\n```json\n{}\n```"},
		{"text after a fence", "```json\n{}\n```\nok", "```json\n{}\n```\nok"},
		{"no newline", "```{}```", "```{}```"},
		{"two words", "```json x\n{}\n```", "```json x\n{}\n```"},
		{"three backticks in the body", "```\na```b\n```", "```\na```b\n```"},
		{"six backticks", "``````", "``````"},
		{"marker after the text", "{}<final>true</final>", "{}<final>true</final>"},
		{"a no-break space is not trimmed", "\u00a0{}", "\u00a0{}"},
	} {
		if got := readDocument(tc.in); got != tc.want {
			t.Errorf("%s: readDocument(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestSchemaCheckConcurrent(t *testing.T) {
	s, err := compileSchema([]byte(`{"$defs":{"node":{"type":"object","properties":{"v":{"type":"integer","minimum":1},"kids":{"type":"array","items":{"$ref":"#/$defs/node"}}},"required":["v"],"additionalProperties":false}},"$ref":"#/$defs/node"}`))
	if err != nil {
		t.Fatal(err)
	}
	doc := `{"v":1,"kids":[{"v":0},{"v":2,"kids":[{"x":1}]},{"v":"s"}]}`
	want := []SchemaProblem{
		{Path: "/kids/0/v", Keyword: "minimum", Message: "must be at least 1"},
		{Path: "/kids/1/kids/0", Keyword: "required", Message: `missing required property "v"`},
		{Path: "/kids/1/kids/0/x", Keyword: "additionalProperties", Message: "property is not allowed"},
		{Path: "/kids/2/v", Keyword: "type", Message: "expected integer, got string"},
	}
	var wg sync.WaitGroup
	errs := make(chan string, 16)
	for range 16 {
		wg.Go(func() {
			for range 50 {
				if got := s.check(doc); !slices.Equal(got, want) {
					errs <- strings.TrimSpace(joinProblems(got))
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Errorf("concurrent check got %s", e)
	}
}

// Nested two-way anyOf over $ref is linear, not exponential: an alternative
// tried at one document path is remembered for the rest of the check.
func TestSchemaAnyOfOverRefIsNotExponential(t *testing.T) {
	const n = 60
	var b strings.Builder
	b.WriteString(`{"$ref":"#/$defs/a0","$defs":{`)
	for i := range n {
		fmt.Fprintf(&b, `"a%d":{"anyOf":[{"$ref":"#/$defs/a%d"},{"$ref":"#/$defs/a%d"}]},`, i, i+1, i+1)
	}
	fmt.Fprintf(&b, `"a%d":{"type":"string"}}}`, n)
	s, err := compileSchema([]byte(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan []SchemaProblem, 1)
	start := time.Now()
	go func() { done <- s.check("1") }()
	select {
	case got := <-done:
		want := []SchemaProblem{{Path: "", Keyword: "anyOf", Message: "matches none of the 2 alternatives"}}
		if !slices.Equal(got, want) {
			t.Errorf("problems = %s", joinProblems(got))
		}
		if d := time.Since(start); d > time.Second {
			t.Errorf("check took %v", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("check of %d nested anyOf levels did not end within 2s", n)
	}
}

// joinProblems joins problems for a test message.
func joinProblems(ps []SchemaProblem) string {
	parts := make([]string, len(ps))
	for i, p := range ps {
		parts[i] = p.String()
	}
	return strings.Join(parts, "; ")
}
