package plexon

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The vectors under testdata/schemamend are shared with the other client
// libraries, which read the same bytes.

type mendVector struct {
	Name   string          `json:"name"`
	Schema json.RawMessage `json:"schema"`
	Text   string          `json:"text"`
	Valid  *bool           `json:"valid"`
	Mended *string         `json:"mended"`
	Mends  []vectorMend    `json:"mends"`
}

type vectorMend struct {
	Kind  string `json:"kind"`
	Count int    `json:"count"`
}

func mendVectorFiles(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("testdata", "schemamend", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no vector files under testdata/schemamend")
	}
	return files
}

func mendsJSON(ms []vectorMend) string {
	if ms == nil {
		ms = []vectorMend{}
	}
	b, _ := json.Marshal(ms)
	return string(b)
}

func quoteOrNull(s *string) string {
	if s == nil {
		return "null"
	}
	b, _ := json.Marshal(*s)
	return string(b)
}

func TestSchemaMendVectors(t *testing.T) {
	for _, file := range mendVectorFiles(t) {
		var vs []mendVector
		readJSONFile(t, file, &vs)
		base := filepath.Base(file)
		for _, v := range vs {
			t.Run(base+": "+v.Name, func(t *testing.T) {
				s, err := compileSchema(v.Schema)
				if err != nil {
					t.Fatalf("vector %q in %s: compile: %v", v.Name, base, err)
				}
				doc := readDocument(v.Text)
				kept, mends, problems := s.checkMended(doc)
				gotMends := make([]vectorMend, len(mends))
				for i, m := range mends {
					gotMends[i] = vectorMend{string(m.Kind), m.Count}
				}
				var gotMended *string
				if len(mends) > 0 {
					gotMended = &kept
				}
				if valid := len(problems) == 0; valid != *v.Valid {
					t.Errorf("vector %q in %s: valid is %v, want %v; problems %v", v.Name, base, valid, *v.Valid, problems)
				}
				if quoteOrNull(gotMended) != quoteOrNull(v.Mended) {
					t.Errorf("vector %q in %s: mended is %s, want %s", v.Name, base, quoteOrNull(gotMended), quoteOrNull(v.Mended))
				}
				if !slices.Equal(gotMends, v.Mends) {
					t.Errorf("vector %q in %s: mends are %s, want %s", v.Name, base, mendsJSON(gotMends), mendsJSON(v.Mends))
				}
				// What the caller keeps: the document as read unless a mend
				// was accepted, and the problems of that document on a miss.
				if len(mends) == 0 && kept != doc {
					t.Errorf("vector %q in %s: kept %q with no mend, want the document as read", v.Name, base, kept)
				}
				if len(problems) > 0 && joinProblems(problems) != joinProblems(s.check(doc)) {
					t.Errorf("vector %q in %s: a miss reports %s, want the problems of the text as read %s",
						v.Name, base, joinProblems(problems), joinProblems(s.check(doc)))
				}
				if len(mends) > 0 && len(s.check(kept)) != 0 {
					t.Errorf("vector %q in %s: a mend was accepted on a text that does not match", v.Name, base)
				}
			})
		}
	}
}

func TestSchemaMendVectorFiles(t *testing.T) {
	seen := map[string]string{}
	for _, file := range mendVectorFiles(t) {
		var vs []mendVector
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
			switch {
			case v.Valid == nil || v.Mends == nil:
				t.Errorf("%s: vector %q misses valid or mends", file, v.Name)
			case (v.Mended != nil) != (len(v.Mends) > 0):
				t.Errorf("%s: vector %q: mended and mends disagree", file, v.Name)
			case v.Mended != nil && !*v.Valid:
				t.Errorf("%s: vector %q: a mended text on a miss", file, v.Name)
			}
			for _, m := range v.Mends {
				if (m.Kind != string(MendEdges) && m.Kind != string(MendNullStrings)) || m.Count < 1 {
					t.Errorf("%s: vector %q: mend %+v", file, v.Name, m)
				}
			}
		}
	}
}

// TestSchemaMendHostileTexts holds checkMended to two promises on texts a
// model could write: it never panics, and a miss is reported with the
// problems of the text as written.
func TestSchemaMendHostileTexts(t *testing.T) {
	s, err := compileSchema([]byte(`{"type":"object","required":["a"],"properties":{"a":{"type":"string"},"l":{"type":"array","items":{"type":"string"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	texts := map[string]string{
		"empty":                  "",
		"only closers":           "}}]]}]",
		"a lone quote":           `"`,
		"100 KB of [":            strings.Repeat("[", 100<<10),
		"100 KB of {":            strings.Repeat(`{"a":`, 20<<10),
		"invalid UTF-8":          "{\"a\":\"\xff\xfe\"}",
		"invalid UTF-8 outside":  "\xff{\"a\":null\xc0",
		"a backslash at the end": `{"a":"x\`,
		"64 levels then a null":  strings.Repeat("[", 64) + "null",
		"nulls everywhere":       `{"a":null,"l":[null,{"a":null}],"z":null`,
		// The opening quote hides the nesting from the depth scan, so the
		// text reaches the edges mend with 200000 closers owed and 200000
		// closers of the other kind to weigh against them.
		"a quote, then deep [ and as many }": `" ` + strings.Repeat("[", 200000) + strings.Repeat("}", 200000),
	}
	for name, text := range texts {
		t.Run(name, func(t *testing.T) {
			doc := readDocument(text)
			start := time.Now()
			kept, mends, problems := s.checkMended(doc)
			// The mend is linear in the text: a bound far above what any of
			// these takes, so the test is not flaky, and far below what a
			// search of the owed closers per closer takes.
			if took := time.Since(start); took > 2*time.Second {
				t.Errorf("checkMended took %v", took)
			}
			if len(problems) > 0 {
				if len(mends) > 0 || kept != doc {
					t.Errorf("a miss kept %q with mends %v", kept, mends)
				}
				if joinProblems(problems) != joinProblems(s.check(doc)) {
					t.Errorf("a miss reports %s, want %s", joinProblems(problems), joinProblems(s.check(doc)))
				}
			} else if len(s.check(kept)) != 0 {
				t.Errorf("no problems, yet the kept text %q does not match", kept)
			}
		})
	}
}
