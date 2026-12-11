package plexon

import (
	"encoding/json"
	"strings"
)

// MendKind names a mend the library made to an answer before checking it.
type MendKind string

const (
	// MendEdges is the document taken out of the text around it.
	MendEdges MendKind = "edges"
	// MendNullStrings is "" written where the answer had null for a plain
	// string.
	MendNullStrings MendKind = "null_strings"
)

// Mend is one mend of an answer and how many places it touched.
type Mend struct {
	Kind  MendKind
	Count int
}

// maxRefHops is how many $ref links the null mend follows from one schema
// position. The compiler already refuses a loop; the cap keeps the walk
// bounded whatever the schema, and is the same number in every library.
const maxRefHops = 32

// checkMended checks doc, a document already read by readDocument, against s
// and tries the mends before it reports a miss. It answers the text to keep
// (doc itself, or the mended document when a mend was accepted), the mends
// that were accepted, and the problems of doc when nothing made it match.
//
// A mend is only ever a candidate: it is kept when the check passes on the
// mended text and on nothing less, and a miss always reports the problems
// of the text the model wrote, never those of a half-mended one.
func (s *schema) checkMended(doc string) (string, []Mend, []SchemaProblem) {
	p0 := s.check(doc)
	if len(p0) == 0 {
		return doc, nil, nil
	}
	if !isWholeDocumentProblem(p0) {
		// A JSON document that misses: only the null mend can help.
		if f, n := s.nullStrings(doc); n > 0 && len(s.check(f)) == 0 {
			return f, []Mend{{MendNullStrings, n}}, nil
		}
		return doc, nil, p0
	}
	if p0[0].Message != "not a JSON document" {
		// An empty answer or one nested too deep: nothing to mend.
		return doc, nil, p0
	}
	e, ok := mendEdges(doc)
	if !ok {
		return doc, nil, p0
	}
	p1 := s.check(e)
	if len(p1) == 0 {
		return e, []Mend{{MendEdges, 1}}, nil
	}
	if isWholeDocumentProblem(p1) {
		return doc, nil, p0
	}
	if f, n := s.nullStrings(e); n > 0 && len(s.check(f)) == 0 {
		return f, []Mend{{MendEdges, 1}, {MendNullStrings, n}}, nil
	}
	return doc, nil, p0
}

// isWholeDocumentProblem reports whether ps is the one problem the check
// gives a text it never walked: empty, nested too deep, or not JSON. Those
// are the only problems with no keyword.
func isWholeDocumentProblem(ps []SchemaProblem) bool {
	return len(ps) == 1 && ps[0].Keyword == "" && ps[0].Path == ""
}

// mendEdges takes the first JSON object or array out of text and mends its
// edges: text before and after it is left out, a closer of the wrong kind
// gets the closers it skipped written in front of it, a closer that matches
// nothing owed is dropped, and closers missing at the end are added after
// one dangling comma is dropped. It answers false when the text has no
// opener, ends inside a string, or needed no mending.
//
// It is a port of RecoverJson in pnoe-ai, kept character for character so
// every library mends the same texts the same way, with one deliberate
// difference: the white space trimmed before the dangling comma is ASCII
// only. It works on bytes; every byte it looks at is ASCII, and a UTF-8
// continuation byte is never one of them, so the result is the one a walk
// over characters gives.
func mendEdges(text string) (string, bool) {
	start := strings.IndexAny(text, "{[")
	if start < 0 {
		return "", false
	}
	out := make([]byte, 0, len(text)-start+8)
	var owed []byte // the closers owed, innermost last
	// How many of each closer owed holds, so "this closer is somewhere in
	// the stack" is a look at a count instead of a search: the mend stays
	// linear in the text however deep the stack grows.
	owedBraces, owedBrackets := 0, 0
	isOwed := func(c byte) bool {
		if c == '}' {
			return owedBraces > 0
		}
		return owedBrackets > 0
	}
	pop := func() byte {
		top := owed[len(owed)-1]
		owed = owed[:len(owed)-1]
		if top == '}' {
			owedBraces--
		} else {
			owedBrackets--
		}
		return top
	}
	inString, escaped := false, false
	for i := start; i < len(text); i++ {
		c := text[i]
		if inString {
			out = append(out, c)
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
			out = append(out, c)
		case '{':
			owed = append(owed, '}')
			owedBraces++
			out = append(out, c)
		case '[':
			owed = append(owed, ']')
			owedBrackets++
			out = append(out, c)
		case '}', ']':
			// A closer of the other kind closes what it skipped first; one
			// that matches nothing owed is a stray and is dropped.
			for len(owed) > 0 && owed[len(owed)-1] != c && isOwed(c) {
				out = append(out, pop())
			}
			if len(owed) > 0 && owed[len(owed)-1] == c {
				out = append(out, pop())
			}
		default:
			out = append(out, c)
		}
		if len(owed) == 0 {
			break
		}
	}
	if inString {
		return "", false
	}
	if len(owed) > 0 {
		for len(out) > 0 && strings.IndexByte(asciiSpace, out[len(out)-1]) >= 0 {
			out = out[:len(out)-1]
		}
		if len(out) > 0 && out[len(out)-1] == ',' {
			out = out[:len(out)-1]
		}
		for i := len(owed) - 1; i >= 0; i-- {
			out = append(out, owed[i])
		}
	}
	if string(out) == text {
		return "", false
	}
	return string(out), true
}

// nullStrings writes "" over every null in doc, a JSON document, that sits
// where the schema asks for a plain string, and answers the text and how
// many it wrote.
//
// It splices the text instead of decoding and encoding it again: a
// re-encode would reorder keys, rewrite number literals such as 1.50 and
// change escapes and white space, so the kept answer would no longer be
// the model's own text with four bytes changed. The tokens of the document
// are walked with their byte offsets beside the schema positions; only the
// offsets of the chosen nulls are recorded.
func (s *schema) nullStrings(doc string) (string, int) {
	dec := json.NewDecoder(strings.NewReader(doc))
	// Numbers as text, as the check reads them: a literal no float holds,
	// such as 1e999, would otherwise break the walk.
	dec.UseNumber()
	w := &nullWalk{dec: dec}
	if !w.value(refChain(s.root)) {
		return doc, 0
	}
	if len(w.at) == 0 {
		return doc, 0
	}
	var b strings.Builder
	b.Grow(len(doc))
	last := 0
	for _, at := range w.at {
		b.WriteString(doc[last:at])
		b.WriteString(`""`)
		last = at + len("null")
	}
	b.WriteString(doc[last:])
	return b.String(), len(w.at)
}

// nullWalk walks the tokens of one document. at holds the byte offsets of
// the nulls to replace, in the order written.
type nullWalk struct {
	dec *json.Decoder
	at  []int
}

// refChain answers the positions of a value whose schema position is n: n,
// then every position its $ref chain reaches, at most maxRefHops links.
func refChain(n *schemaNode) []*schemaNode {
	if n == nil {
		return nil
	}
	chain := []*schemaNode{n}
	for hop := 0; hop < maxRefHops && n.ref != nil; hop++ {
		n = n.ref
		chain = append(chain, n)
	}
	return chain
}

// isPlainString reports a position that asks for a string and nothing
// else: type exactly "string", no enum, no const.
func isPlainString(n *schemaNode) bool {
	return len(n.types) == 1 && n.types[0] == "string" && !n.hasEnum && !n.hasConst
}

// value walks one value whose positions are ps. It answers false when the
// tokens end early or break; the caller then mends nothing. A document the
// check accepted as JSON does not do that: the check reads it with the same
// decoder, numbers as text, and nests it no deeper than 64 levels.
func (w *nullWalk) value(ps []*schemaNode) bool {
	tok, err := w.dec.Token()
	if err != nil {
		return false
	}
	switch t := tok.(type) {
	case nil:
		for _, p := range ps {
			if isPlainString(p) {
				// InputOffset is the end of the token just read.
				w.at = append(w.at, int(w.dec.InputOffset())-len("null"))
				break
			}
		}
	case json.Delim:
		switch t {
		case '{':
			for w.dec.More() {
				key, err := w.dec.Token()
				if err != nil {
					return false
				}
				name, ok := key.(string)
				if !ok {
					return false
				}
				var member []*schemaNode
				for _, p := range ps {
					if child, ok := p.properties[name]; ok {
						member = refChain(child)
						break
					}
				}
				if !w.value(member) {
					return false
				}
			}
		case '[':
			var item []*schemaNode
			for _, p := range ps {
				if p.items != nil {
					item = refChain(p.items)
					break
				}
			}
			for w.dec.More() {
				if !w.value(item) {
					return false
				}
			}
		default:
			return false
		}
		if _, err := w.dec.Token(); err != nil { // the closer
			return false
		}
	}
	return true
}
