package plexon

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// This file holds the library's own check of a JSON document against the
// JSON Schema of a response format or a tool. It covers a fixed part of
// JSON Schema 2020-12: the keywords a response format needs. A schema that
// uses anything beyond that part is refused before the request is sent, so
// a check never passes a document by skipping a rule it cannot read.
//
// The other client libraries implement the same rules. The shared vectors
// under testdata/schemacheck and testdata/schematexts hold them to the same
// answers, letter for letter.

// ErrUnsupportedSchema is returned, before any request is sent, for a schema
// the library cannot check: it uses a keyword outside the checked part of
// JSON Schema, a keyword holds a value of the wrong shape, a $ref leaves the
// document, points at nothing or loops back to itself, or the schema is
// nested deeper than 512 levels.
var ErrUnsupportedSchema = errors.New("plexon: the schema cannot be checked")

// SchemaProblem is one place where a JSON document does not match its
// schema.
type SchemaProblem struct {
	// Path is the JSON Pointer of the place in the document, "" for the
	// whole document.
	Path string `json:"path"`
	// Keyword is the schema keyword whose rule failed, "" when the text is
	// not a JSON document at all.
	Keyword string `json:"keyword"`
	// Message says what is wrong, in plain words.
	Message string `json:"message"`
}

// String answers the problem as "<path>: <message>", with the whole
// document written (root).
func (p SchemaProblem) String() string {
	path := p.Path
	if path == "" {
		path = "(root)"
	}
	return path + ": " + p.Message
}

// maxProblems is where the check stops counting.
const maxProblems = 10

// maxDepth is the deepest nesting of objects and arrays a document may have.
const maxDepth = 64

// maxSchemaDepth is the deepest nesting of objects and arrays a schema may
// have, counted as the document's is: the outermost { is level 1.
const maxSchemaDepth = 512

// schemaRefusal is the reason a schema cannot be checked. Its text is the
// core refusal text that every client library shares.
type schemaRefusal struct{ text string }

func (r *schemaRefusal) Error() string { return r.text }

// Is lets errors.Is match [ErrUnsupportedSchema].
func (r *schemaRefusal) Is(target error) bool { return target == ErrUnsupportedSchema }

func refuseKeyword(keyword, ptr string) error {
	return &schemaRefusal{`schema keyword "` + keyword + `" at ` + ptr + ` is not supported by the check`}
}

func refuseMalformed(keyword, ptr, reason string) error {
	return &schemaRefusal{`schema keyword "` + keyword + `" at ` + ptr + ` is malformed: ` + reason}
}

func refuseRef(ref, ptr, what string) error {
	return &schemaRefusal{`schema $ref "` + ref + `" at ` + ptr + ` ` + what}
}

func refuseNotSchema(ptr string) error {
	if ptr == "" {
		ptr = "(root)"
	}
	return &schemaRefusal{`schema at ` + ptr + ` is not an object or a boolean`}
}

// refusedKeywords are the keywords JSON Schema gives a meaning that this
// check does not test. A schema that holds one is refused, because passing
// a document while ignoring one of its rules would be a false yes. The last
// four belong to older drafts, whose validators still assert them.
var refusedKeywords = map[string]bool{
	"allOf": true, "oneOf": true, "not": true, "if": true, "then": true, "else": true,
	"pattern": true, "patternProperties": true, "propertyNames": true,
	"prefixItems": true, "contains": true, "minContains": true, "maxContains": true,
	"uniqueItems": true, "multipleOf": true, "minProperties": true, "maxProperties": true,
	"dependentRequired": true, "dependentSchemas": true,
	"unevaluatedProperties": true, "unevaluatedItems": true,
	"$anchor": true, "$dynamicRef": true, "$dynamicAnchor": true, "$vocabulary": true,
	"contentEncoding": true, "contentMediaType": true, "contentSchema": true,
	"dependencies": true, "additionalItems": true, "$recursiveRef": true, "$recursiveAnchor": true,
}

var typeNames = []string{"null", "boolean", "object", "array", "number", "string", "integer"}

// schema is a compiled JSON Schema. It is never changed after compileSchema
// returns, so one value serves any number of concurrent checks.
type schema struct {
	root *schemaNode
}

// schemaNode is one schema position: a boolean schema or a schema object.
type schemaNode struct {
	ptr           string // JSON Pointer of the position in the schema
	always, never bool   // the boolean schemas true and false

	ref        *schemaNode
	refText    string // the $ref as written
	refPtr     string // pointer of the $ref keyword
	types      []string
	enum       []any
	hasEnum    bool
	constValue any
	hasConst   bool

	minimum, maximum, exclusiveMinimum, exclusiveMaximum *schemaBound

	minLength, maxLength, minItems, maxItems int64 // -1 when absent

	items                *schemaNode
	required             []string
	properties           map[string]*schemaNode
	additionalProperties *schemaNode
	anyOf                []*schemaNode
}

// schemaBound is a numeric bound with its literal as written, which the
// problem message repeats.
type schemaBound struct {
	literal string
	value   decimal
}

type pendingRef struct {
	node   *schemaNode
	target string // canonical pointer of the target
	raw    any
}

type schemaCompiler struct {
	doc     any
	nodes   map[string]*schemaNode
	order   []*schemaNode
	pending []pendingRef
}

// compileSchema compiles the schema's JSON bytes. The error is a
// *schemaRefusal: the first reason found, walking members in code point
// order of their names.
func compileSchema(raw []byte) (*schema, error) {
	// The nesting is measured on the text before the parse, the way the
	// depth of a document is, so the limit is the same number in every
	// library whatever its own parser allows.
	if tooDeep(raw, maxSchemaDepth) {
		return nil, &schemaRefusal{"schema is nested deeper than " + strconv.Itoa(maxSchemaDepth) + " levels"}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, refuseNotSchema("")
	}
	c := &schemaCompiler{doc: doc, nodes: map[string]*schemaNode{}}
	root, err := c.compile(doc, "")
	if err != nil {
		return nil, err
	}
	// Link every $ref. A target that the walk did not reach (a position
	// inside a definition that is not itself a schema keyword) is compiled
	// here, which may add references of its own.
	for i := 0; i < len(c.pending); i++ {
		p := c.pending[i]
		t, err := c.compile(p.raw, p.target)
		if err != nil {
			return nil, err
		}
		p.node.ref = t
	}
	if err := c.findLoop(); err != nil {
		return nil, err
	}
	return &schema{root: root}, nil
}

func escapePointer(s string) string {
	if !strings.ContainsAny(s, "~/") {
		return s
	}
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}

// sortedKeys answers the names of m in code point order, which is the byte
// order of UTF-8.
func sortedKeys(m map[string]any) []string { return slices.Sorted(maps.Keys(m)) }

func (c *schemaCompiler) compile(v any, ptr string) (*schemaNode, error) {
	if n, ok := c.nodes[ptr]; ok {
		return n, nil
	}
	n := &schemaNode{ptr: ptr, minLength: -1, maxLength: -1, minItems: -1, maxItems: -1}
	switch t := v.(type) {
	case bool:
		n.always, n.never = t, !t
		c.nodes[ptr] = n
		c.order = append(c.order, n)
		return n, nil
	case map[string]any:
		c.nodes[ptr] = n
		c.order = append(c.order, n)
		for _, k := range sortedKeys(t) {
			if err := c.keyword(n, k, t[k], ptr+"/"+escapePointer(k)); err != nil {
				return nil, err
			}
		}
		return n, nil
	default:
		return nil, refuseNotSchema(ptr)
	}
}

func (c *schemaCompiler) keyword(n *schemaNode, k string, v any, kp string) error {
	switch k {
	case "type":
		return compileType(n, v, kp)
	case "properties":
		m, ok := v.(map[string]any)
		if !ok {
			return refuseMalformed(k, kp, "must be an object")
		}
		n.properties = make(map[string]*schemaNode, len(m))
		for _, name := range sortedKeys(m) {
			child, err := c.compile(m[name], kp+"/"+escapePointer(name))
			if err != nil {
				return err
			}
			n.properties[name] = child
		}
	case "$defs", "definitions":
		m, ok := v.(map[string]any)
		if !ok {
			return refuseMalformed(k, kp, "must be an object")
		}
		for _, name := range sortedKeys(m) {
			if _, err := c.compile(m[name], kp+"/"+escapePointer(name)); err != nil {
				return err
			}
		}
	case "additionalProperties", "items":
		child, err := c.compile(v, kp)
		if err != nil {
			return err
		}
		if k == "items" {
			n.items = child
		} else {
			n.additionalProperties = child
		}
	case "anyOf":
		l, ok := v.([]any)
		if !ok || len(l) == 0 {
			return refuseMalformed(k, kp, "must be a list of at least one schema")
		}
		for i, alt := range l {
			child, err := c.compile(alt, kp+"/"+strconv.Itoa(i))
			if err != nil {
				return err
			}
			n.anyOf = append(n.anyOf, child)
		}
	case "required":
		l, ok := v.([]any)
		if !ok {
			return refuseMalformed(k, kp, "must be a list of strings")
		}
		for _, e := range l {
			s, ok := e.(string)
			if !ok {
				return refuseMalformed(k, kp, "must be a list of strings")
			}
			n.required = append(n.required, s)
		}
	case "enum":
		l, ok := v.([]any)
		if !ok {
			return refuseMalformed(k, kp, "must be a list")
		}
		n.enum, n.hasEnum = l, true
	case "const":
		n.constValue, n.hasConst = v, true
	case "minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum":
		num, ok := v.(json.Number)
		if !ok {
			return refuseMalformed(k, kp, "must be a number")
		}
		b := &schemaBound{literal: string(num), value: parseDecimal(string(num))}
		if b.value.opaque {
			// An exponent beyond plus or minus 1000 cannot be compared, and a
			// bound that asserts nothing would pass every number.
			return refuseMalformed(k, kp, "must be a number")
		}
		switch k {
		case "minimum":
			n.minimum = b
		case "maximum":
			n.maximum = b
		case "exclusiveMinimum":
			n.exclusiveMinimum = b
		default:
			n.exclusiveMaximum = b
		}
	case "minLength", "maxLength", "minItems", "maxItems":
		num, ok := v.(json.Number)
		var count int64
		if ok {
			count, ok = parseDecimal(string(num)).count()
		}
		if !ok {
			return refuseMalformed(k, kp, "must be a non-negative integer")
		}
		switch k {
		case "minLength":
			n.minLength = count
		case "maxLength":
			n.maxLength = count
		case "minItems":
			n.minItems = count
		default:
			n.maxItems = count
		}
	case "$ref":
		ref, ok := v.(string)
		if !ok {
			return refuseMalformed(k, kp, "must be a string")
		}
		target, raw, err := c.resolve(ref, kp)
		if err != nil {
			return err
		}
		n.refText, n.refPtr = ref, kp
		c.pending = append(c.pending, pendingRef{node: n, target: target, raw: raw})
	case "$id":
		if n.ptr != "" {
			return refuseKeyword(k, kp)
		}
	default:
		if refusedKeywords[k] {
			return refuseKeyword(k, kp)
		}
		// A keyword that is read and not asserted, or a name JSON Schema
		// does not know: ignored, and its value is not walked.
	}
	return nil
}

func compileType(n *schemaNode, v any, kp string) error {
	const shape = "must be a type name or a list of type names"
	var names []string
	switch t := v.(type) {
	case string:
		names = []string{t}
	case []any:
		if len(t) == 0 {
			return refuseMalformed("type", kp, shape)
		}
		for _, e := range t {
			s, ok := e.(string)
			if !ok {
				return refuseMalformed("type", kp, shape)
			}
			names = append(names, s)
		}
	default:
		return refuseMalformed("type", kp, shape)
	}
	for _, name := range names {
		if !slices.Contains(typeNames, name) {
			return refuseMalformed("type", kp, `unknown type "`+name+`"`)
		}
	}
	n.types = names
	return nil
}

// resolve finds the target of a $ref inside the schema's own document. It
// answers the target's canonical pointer and its raw value.
func (c *schemaCompiler) resolve(ref, kp string) (string, any, error) {
	if ref == "#" {
		return "", c.doc, nil
	}
	if !strings.HasPrefix(ref, "#") {
		return "", nil, refuseRef(ref, kp, "leaves the document")
	}
	nothing := refuseRef(ref, kp, "points at nothing")
	frag, err := url.PathUnescape(ref[1:])
	if err != nil || !strings.HasPrefix(frag, "/") {
		return "", nil, nothing
	}
	segs := strings.Split(frag[1:], "/")
	for i, s := range segs {
		u, ok := unescapePointerSegment(s)
		if !ok {
			return "", nil, nothing
		}
		segs[i] = u
	}
	if segs[0] != "$defs" && segs[0] != "definitions" {
		return "", nil, refuseRef(ref, kp, "leaves the document")
	}
	if len(segs) == 1 {
		// The map of definitions itself is not a schema.
		return "", nil, nothing
	}
	cur := c.doc
	var canon strings.Builder
	for _, s := range segs {
		switch t := cur.(type) {
		case map[string]any:
			next, ok := t[s]
			if !ok {
				return "", nil, nothing
			}
			cur = next
		case []any:
			i, err := strconv.Atoi(s)
			if err != nil || i < 0 || i >= len(t) || strconv.Itoa(i) != s {
				return "", nil, nothing
			}
			cur = t[i]
		default:
			return "", nil, nothing
		}
		canon.WriteString("/" + escapePointer(s))
	}
	switch cur.(type) {
	case map[string]any, bool:
		return canon.String(), cur, nil
	}
	return "", nil, nothing
}

// unescapePointerSegment turns ~1 into / and ~0 into ~, and refuses any
// other use of ~.
func unescapePointerSegment(s string) (string, bool) {
	if !strings.Contains(s, "~") {
		return s, true
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '~' {
			b.WriteByte(s[i])
			continue
		}
		if i+1 == len(s) || (s[i+1] != '0' && s[i+1] != '1') {
			return "", false
		}
		if s[i+1] == '0' {
			b.WriteByte('~')
		} else {
			b.WriteByte('/')
		}
		i++
	}
	return b.String(), true
}

// findLoop refuses a cycle of $ref and anyOf edges: a walk that comes back
// to a schema without stepping into the document. Schemas are tried in the
// order the compile reached them, edges in the order $ref then anyOf.
func (c *schemaCompiler) findLoop() error {
	const (
		unseen = iota
		onPath
		done
	)
	state := map[*schemaNode]int{}
	// path holds the nodes on the current walk; refAt[i] is true when the
	// edge out of path[i] that is being followed is the node's $ref.
	var path []*schemaNode
	var refAt []bool
	var visit func(n *schemaNode) error
	visit = func(n *schemaNode) error {
		state[n] = onPath
		path = append(path, n)
		refAt = append(refAt, false)
		last := len(path) - 1
		closing := func(to *schemaNode, viaRef bool) error {
			// Report the $ref that closes the loop; when an anyOf edge
			// closes it, the last $ref followed inside the loop.
			if viaRef {
				return refuseRef(n.refText, n.refPtr, "loops back to itself")
			}
			start := slices.Index(path, to)
			for i := last - 1; i >= start; i-- {
				if refAt[i] {
					return refuseRef(path[i].refText, path[i].refPtr, "loops back to itself")
				}
			}
			return nil // unreachable: a loop needs a $ref
		}
		if n.ref != nil {
			refAt[last] = true
			switch state[n.ref] {
			case onPath:
				return closing(n.ref, true)
			case unseen:
				if err := visit(n.ref); err != nil {
					return err
				}
			}
			refAt[last] = false
		}
		for _, alt := range n.anyOf {
			switch state[alt] {
			case onPath:
				return closing(alt, false)
			case unseen:
				if err := visit(alt); err != nil {
					return err
				}
			}
		}
		path, refAt = path[:last], refAt[:last]
		state[n] = done
		return nil
	}
	for _, n := range c.order {
		if state[n] == unseen {
			if err := visit(n); err != nil {
				return err
			}
		}
	}
	return nil
}

// readDocument takes the JSON document out of an answer: it trims white
// space (space, tab, CR and LF only), cuts one leading <final> marker and
// takes off one Markdown code fence around the whole text. Anything else is
// left as it is.
func readDocument(text string) string {
	s := trimASCIISpace(text)
	for _, m := range []string{"<final>true</final>", "<final>false</final>"} {
		if rest, ok := strings.CutPrefix(s, m); ok {
			s = rest
			break
		}
	}
	s = trimASCIISpace(s)
	if body, ok := oneFencedBlock(s); ok {
		return trimASCIISpace(body)
	}
	return s
}

const asciiSpace = " \t\r\n"

func trimASCIISpace(s string) string { return strings.Trim(s, asciiSpace) }

// oneFencedBlock answers the body of s when s is exactly one fenced block:
// three backticks, an opening line of at most one word, a body without
// three backticks in a row, three backticks.
func oneFencedBlock(s string) (string, bool) {
	const fence = "```"
	if len(s) < 2*len(fence) || !strings.HasPrefix(s, fence) || !strings.HasSuffix(s, fence) {
		return "", false
	}
	open, body, ok := strings.Cut(s[len(fence):len(s)-len(fence)], "\n")
	if !ok || strings.ContainsAny(trimASCIISpace(open), asciiSpace) || strings.Contains(body, fence) {
		return "", false
	}
	return body, true
}

// check answers the problems of text, a document already read by
// readDocument, against s: nil when it matches, at most ten otherwise.
func (s *schema) check(text string) []SchemaProblem {
	whole := func(msg string) []SchemaProblem { return []SchemaProblem{{Message: msg}} }
	if text == "" {
		return whole("empty answer")
	}
	if tooDeep(text, maxDepth) {
		return whole("nested deeper than " + strconv.Itoa(maxDepth) + " levels")
	}
	if !json.Valid([]byte(text)) {
		return whole("not a JSON document")
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return whole("not a JSON document")
	}
	r := &checkRun{limit: maxProblems, tried: map[triedKey]bool{}}
	r.eval(s.root, doc, "", "")
	return r.problems
}

// tooDeep scans the text, before any parse, for objects and arrays nested
// deeper than limit. Brackets inside string literals do not count.
func tooDeep[T string | []byte](text T, limit int) bool {
	depth, inString, backslashes := 0, false, 0
	for i := 0; i < len(text); i++ {
		b := text[i]
		if inString {
			switch {
			case b == '\\':
				backslashes++
				continue
			case b == '"' && backslashes%2 == 0:
				inString = false
			}
			backslashes = 0
			continue
		}
		switch b {
		case '"':
			inString, backslashes = true, 0
		case '{', '[':
			depth++
			if depth > limit {
				return true
			}
		case '}', ']':
			depth--
		}
	}
	return false
}

// checkRun collects problems up to its limit. An anyOf alternative is tried
// with a run of limit 1, since only "matches or not" counts there.
type checkRun struct {
	problems []SchemaProblem
	limit    int
	// tried remembers, for the whole check, whether an anyOf alternative
	// matched the value at a document path. Every run of one check shares
	// it. Without it, anyOf nested over $ref tries the same alternative at
	// the same place again and again, exponential in the depth. It lives
	// here and never on the compiled schema, which stays read-only for
	// concurrent checks.
	tried map[triedKey]bool
}

// triedKey is one anyOf alternative at one document path. Within a check
// the path fixes the value, so the answer never changes.
type triedKey struct {
	alt  *schemaNode
	path string
}

func (r *checkRun) full() bool { return len(r.problems) >= r.limit }

func (r *checkRun) add(path, keyword, msg string) {
	if !r.full() {
		r.problems = append(r.problems, SchemaProblem{Path: path, Keyword: keyword, Message: msg})
	}
}

// eval checks value v at path against n. via is the keyword that led to n,
// which names the problem when n is the false schema.
func (r *checkRun) eval(n *schemaNode, v any, path, via string) {
	if r.full() || n.always {
		return
	}
	if n.never {
		if via == "additionalProperties" {
			r.add(path, via, "property is not allowed")
		} else {
			r.add(path, via, "no value is allowed here")
		}
		return
	}
	if n.ref != nil {
		r.eval(n.ref, v, path, "$ref")
		if r.full() {
			return
		}
	}
	if n.types != nil {
		actual := jsonTypeOf(v)
		if !slices.ContainsFunc(n.types, func(t string) bool {
			return t == actual || t == "number" && actual == "integer"
		}) {
			r.add(path, "type", "expected "+strings.Join(n.types, " or ")+", got "+actual)
			return
		}
	}
	if n.hasEnum && !slices.ContainsFunc(n.enum, func(e any) bool { return jsonEqual(e, v) }) {
		r.add(path, "enum", "not one of the allowed values")
	}
	if n.hasConst && !jsonEqual(n.constValue, v) {
		r.add(path, "const", "not the required value")
	}
	switch t := v.(type) {
	case json.Number:
		r.checkNumber(n, parseDecimal(string(t)), path)
	case string:
		k := int64(utf8.RuneCountInString(t))
		if n.minLength >= 0 && k < n.minLength {
			r.add(path, "minLength", "must have at least "+itoa(n.minLength)+" characters, has "+itoa(k))
		}
		if n.maxLength >= 0 && k > n.maxLength {
			r.add(path, "maxLength", "must have at most "+itoa(n.maxLength)+" characters, has "+itoa(k))
		}
	case []any:
		k := int64(len(t))
		if n.minItems >= 0 && k < n.minItems {
			r.add(path, "minItems", "must have at least "+itoa(n.minItems)+" items, has "+itoa(k))
		}
		if n.maxItems >= 0 && k > n.maxItems {
			r.add(path, "maxItems", "must have at most "+itoa(n.maxItems)+" items, has "+itoa(k))
		}
		if n.items != nil {
			for i, e := range t {
				if r.full() {
					return
				}
				r.eval(n.items, e, path+"/"+strconv.Itoa(i), "items")
			}
		}
	case map[string]any:
		for _, name := range n.required {
			if _, ok := t[name]; !ok {
				r.add(path, "required", `missing required property "`+name+`"`)
			}
		}
		if n.properties != nil || n.additionalProperties != nil {
			for _, name := range sortedKeys(t) {
				if r.full() {
					return
				}
				p := path + "/" + escapePointer(name)
				if child, ok := n.properties[name]; ok {
					r.eval(child, t[name], p, "properties")
				} else if n.additionalProperties != nil {
					r.eval(n.additionalProperties, t[name], p, "additionalProperties")
				}
			}
		}
	}
	if n.anyOf != nil && !r.full() {
		for _, alt := range n.anyOf {
			key := triedKey{alt, path}
			matched, ok := r.tried[key]
			if !ok {
				try := &checkRun{limit: 1, tried: r.tried}
				try.eval(alt, v, path, "anyOf")
				matched = len(try.problems) == 0
				r.tried[key] = matched
			}
			if matched {
				return
			}
		}
		r.add(path, "anyOf", "matches none of the "+strconv.Itoa(len(n.anyOf))+" alternatives")
	}
}

func (r *checkRun) checkNumber(n *schemaNode, d decimal, path string) {
	if b := n.minimum; b != nil {
		if c, ok := d.cmp(b.value); ok && c < 0 {
			r.add(path, "minimum", "must be at least "+b.literal)
		}
	}
	if b := n.maximum; b != nil {
		if c, ok := d.cmp(b.value); ok && c > 0 {
			r.add(path, "maximum", "must be at most "+b.literal)
		}
	}
	if b := n.exclusiveMinimum; b != nil {
		if c, ok := d.cmp(b.value); ok && c <= 0 {
			r.add(path, "exclusiveMinimum", "must be greater than "+b.literal)
		}
	}
	if b := n.exclusiveMaximum; b != nil {
		if c, ok := d.cmp(b.value); ok && c >= 0 {
			r.add(path, "exclusiveMaximum", "must be less than "+b.literal)
		}
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func jsonTypeOf(v any) string {
	switch t := v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	case json.Number:
		if parseDecimal(string(t)).isInteger() {
			return "integer"
		}
		return "number"
	}
	return "null"
}

// jsonEqual compares two decoded JSON values as JSON values: numbers by
// their exact value, strings code point for code point, lists in order and
// objects by their member set.
func jsonEqual(a, b any) bool {
	switch x := a.(type) {
	case nil:
		return b == nil
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	case string:
		y, ok := b.(string)
		return ok && x == y
	case json.Number:
		y, ok := b.(json.Number)
		return ok && parseDecimal(string(x)).equal(parseDecimal(string(y)))
	case []any:
		y, ok := b.([]any)
		return ok && slices.EqualFunc(x, y, jsonEqual)
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, xv := range x {
			yv, ok := y[k]
			if !ok || !jsonEqual(xv, yv) {
				return false
			}
		}
		return true
	}
	return false
}

// decimal is an exact JSON number: digits times ten to the power exp. It
// never goes through a float, so 9007199254740993 stays itself and 1e-400
// stays above zero.
type decimal struct {
	neg    bool
	digits string // no leading or trailing zeros; "" for zero
	exp    int64
	// opaque marks a literal whose written exponent is beyond plus or
	// minus 1000. It is not an integer, it equals only the same literal,
	// and no bound is asserted against it.
	opaque  bool
	literal string
}

const maxExponent = 1000

// parseDecimal reads a JSON number literal. The literal is valid JSON: the
// document and the schema were both parsed before.
func parseDecimal(lit string) decimal {
	d := decimal{literal: lit}
	s := lit
	if strings.HasPrefix(s, "-") {
		d.neg, s = true, s[1:]
	}
	mant, expPart, hasExp := strings.Cut(strings.ToLower(s), "e")
	var exp int64
	if hasExp {
		expPart = strings.TrimPrefix(expPart, "+")
		sign := int64(1)
		if strings.HasPrefix(expPart, "-") {
			sign, expPart = -1, expPart[1:]
		}
		expPart = strings.TrimLeft(expPart, "0")
		if len(expPart) > 4 {
			d.opaque = true
			return d
		}
		e, _ := strconv.ParseInt("0"+expPart, 10, 64)
		if e > maxExponent {
			d.opaque = true
			return d
		}
		exp = sign * e
	}
	intPart, frac, _ := strings.Cut(mant, ".")
	digits := strings.TrimLeft(intPart+frac, "0")
	exp -= int64(len(frac))
	trimmed := strings.TrimRight(digits, "0")
	exp += int64(len(digits) - len(trimmed))
	d.digits, d.exp = trimmed, exp
	if d.digits == "" {
		d.neg, d.exp = false, 0
	}
	return d
}

func (d decimal) isInteger() bool { return !d.opaque && (d.digits == "" || d.exp >= 0) }

// count answers d as a whole number from 0 to 2147483647.
func (d decimal) count() (int64, bool) {
	if !d.isInteger() || d.neg {
		return 0, false
	}
	if d.digits == "" {
		return 0, true
	}
	if int64(len(d.digits))+d.exp > 10 {
		return 0, false
	}
	n, err := strconv.ParseInt(d.digits+strings.Repeat("0", int(d.exp)), 10, 64)
	if err != nil || n > 2147483647 {
		return 0, false
	}
	return n, true
}

func (d decimal) equal(e decimal) bool {
	if d.opaque || e.opaque {
		return d.opaque && e.opaque && d.literal == e.literal
	}
	return d.neg == e.neg && d.digits == e.digits && d.exp == e.exp
}

// cmp answers -1, 0 or 1. ok is false when either side is opaque.
func (d decimal) cmp(e decimal) (int, bool) {
	if d.opaque || e.opaque {
		return 0, false
	}
	ds, es := d.sign(), e.sign()
	if ds != es {
		if ds < es {
			return -1, true
		}
		return 1, true
	}
	if ds == 0 {
		return 0, true
	}
	m := d.cmpMagnitude(e)
	if ds < 0 {
		m = -m
	}
	return m, true
}

func (d decimal) sign() int {
	switch {
	case d.digits == "":
		return 0
	case d.neg:
		return -1
	}
	return 1
}

// cmpMagnitude compares two non-zero absolute values.
func (d decimal) cmpMagnitude(e decimal) int {
	// The position of the leading digit decides first.
	da, ea := d.exp+int64(len(d.digits)), e.exp+int64(len(e.digits))
	if da != ea {
		if da < ea {
			return -1
		}
		return 1
	}
	// Same leading position: compare digit by digit, the shorter one
	// padded with zeros.
	a, b := d.digits, e.digits
	for i := 0; i < max(len(a), len(b)); i++ {
		var x, y byte = '0', '0'
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

// repairText is the message that asks the model to answer again after a
// mismatch, naming every problem.
func repairText(problems []SchemaProblem) string {
	parts := make([]string, len(problems))
	for i, p := range problems {
		parts[i] = p.String()
	}
	return "Your previous answer did not match the required JSON schema. Problems: " +
		strings.Join(parts, "; ") +
		". Answer again with the JSON document only: no Markdown code fence and no other text."
}
