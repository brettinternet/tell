package delivery

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/rrethy/ahocorasick"
)

// filterContext holds the per-match inputs exposed to Betterleaks filter
// expressions via finding["..."] and attributes["..."].
type filterContext struct {
	secret            string
	match             string
	line              string
	fragmentRaw       string
	matchStartIdx     int
	matchEndIdx       int
	matchLineStartIdx int
	matchLineEndIdx   int
}

type filterProgram struct {
	root filterNode
}

func (p *filterProgram) eval(ctx *filterContext) (bool, error) {
	if p == nil || p.root == nil {
		return false, nil
	}
	var vars map[string]any
	v, err := p.root.eval(ctx, &vars)
	if err != nil {
		return false, err
	}
	b, ok := v.(bool)
	if !ok {
		return false, fmt.Errorf("filter expression returned %T, want bool", v)
	}
	return b, nil
}

func compileFilter(src string) (*filterProgram, error) {
	src = strings.TrimSpace(src)
	if src == "" {
		return nil, nil
	}
	tokens, err := lexFilter(src)
	if err != nil {
		return nil, err
	}
	p := &filterParser{tokens: tokens}
	root, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if p.peek().kind != tokEOF {
		return nil, fmt.Errorf("unexpected token %q", p.peek().text)
	}
	return &filterProgram{root: root}, nil
}

type tokKind int

const (
	tokEOF tokKind = iota
	tokIdent
	tokString
	tokInt
	tokFloat
	tokLParen
	tokRParen
	tokLBracket
	tokRBracket
	tokComma
	tokDot
	tokSemi
	tokColon
	tokQuestion
	tokAssign
	tokOr
	tokAnd
	tokNot
	tokEQ
	tokNE
	tokLT
	tokLE
	tokGT
	tokGE
	tokPlus
	tokMinus
)

type filterToken struct {
	kind tokKind
	text string
}

func lexFilter(src string) ([]filterToken, error) {
	var out []filterToken
	for i := 0; i < len(src); {
		c := src[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			i++
			continue
		}
		if c == '/' && i+1 < len(src) && src[i+1] == '/' {
			for i < len(src) && src[i] != '\n' {
				i++
			}
			continue
		}
		if c == '`' {
			start := i + 1
			end := strings.IndexByte(src[start:], '`')
			if end < 0 {
				return nil, fmt.Errorf("unterminated raw string")
			}
			out = append(out, filterToken{kind: tokString, text: src[start : start+end]})
			i = start + end + 1
			continue
		}
		if c == '"' {
			i++
			var sb strings.Builder
			closed := false
			for i < len(src) {
				ch := src[i]
				if ch == '"' {
					i++
					closed = true
					break
				}
				if ch == '\\' {
					i++
					if i >= len(src) {
						return nil, fmt.Errorf("unterminated escape in string")
					}
					switch src[i] {
					case '"', '\\', '/':
						sb.WriteByte(src[i])
					case 'n':
						sb.WriteByte('\n')
					case 'r':
						sb.WriteByte('\r')
					case 't':
						sb.WriteByte('\t')
					default:
						sb.WriteByte('\\')
						sb.WriteByte(src[i])
					}
					i++
					continue
				}
				sb.WriteByte(ch)
				i++
			}
			if !closed {
				return nil, fmt.Errorf("unterminated string")
			}
			out = append(out, filterToken{kind: tokString, text: sb.String()})
			continue
		}
		if c >= '0' && c <= '9' {
			start := i
			isFloat := false
			for i < len(src) && (src[i] >= '0' && src[i] <= '9' || src[i] == '.') {
				if src[i] == '.' {
					isFloat = true
				}
				i++
			}
			kind := tokInt
			if isFloat {
				kind = tokFloat
			}
			out = append(out, filterToken{kind: kind, text: src[start:i]})
			continue
		}
		if unicode.IsLetter(rune(c)) || c == '_' {
			start := i
			for i < len(src) && (unicode.IsLetter(rune(src[i])) || unicode.IsDigit(rune(src[i])) || src[i] == '_') {
				i++
			}
			out = append(out, filterToken{kind: tokIdent, text: src[start:i]})
			continue
		}
		if i+1 < len(src) {
			two := src[i : i+2]
			var k tokKind
			switch two {
			case "||":
				k = tokOr
			case "&&":
				k = tokAnd
			case "==":
				k = tokEQ
			case "!=":
				k = tokNE
			case "<=":
				k = tokLE
			case ">=":
				k = tokGE
			}
			if k != 0 {
				out = append(out, filterToken{kind: k, text: two})
				i += 2
				continue
			}
		}
		var k tokKind
		switch c {
		case '(':
			k = tokLParen
		case ')':
			k = tokRParen
		case '[':
			k = tokLBracket
		case ']':
			k = tokRBracket
		case ',':
			k = tokComma
		case '.':
			k = tokDot
		case ';':
			k = tokSemi
		case ':':
			k = tokColon
		case '?':
			k = tokQuestion
		case '=':
			k = tokAssign
		case '!':
			k = tokNot
		case '<':
			k = tokLT
		case '>':
			k = tokGT
		case '+':
			k = tokPlus
		case '-':
			k = tokMinus
		default:
			return nil, fmt.Errorf("unexpected character %q", c)
		}
		out = append(out, filterToken{kind: k, text: string(c)})
		i++
	}
	out = append(out, filterToken{kind: tokEOF})
	return out, nil
}

type filterParser struct {
	tokens []filterToken
	pos    int
}

func (p *filterParser) peek() filterToken {
	if p.pos >= len(p.tokens) {
		return filterToken{kind: tokEOF}
	}
	return p.tokens[p.pos]
}

func (p *filterParser) next() filterToken {
	t := p.peek()
	if p.pos < len(p.tokens) {
		p.pos++
	}
	return t
}

func (p *filterParser) expect(k tokKind) (filterToken, error) {
	t := p.next()
	if t.kind != k {
		return t, fmt.Errorf("unexpected token %q", t.text)
	}
	return t, nil
}

func (p *filterParser) parseExpr() (filterNode, error) {
	if p.peek().kind == tokIdent && p.peek().text == "let" {
		p.next()
		name, err := p.expect(tokIdent)
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(tokAssign); err != nil {
			return nil, err
		}
		val, err := p.parseTernary()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(tokSemi); err != nil {
			return nil, err
		}
		body, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		return &letNode{name: name.text, val: val, body: body}, nil
	}
	return p.parseTernary()
}

func (p *filterParser) parseTernary() (filterNode, error) {
	cond, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	if p.peek().kind != tokQuestion {
		return cond, nil
	}
	p.next()
	thenExpr, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(tokColon); err != nil {
		return nil, err
	}
	elseExpr, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	return &ternaryNode{cond: cond, thenExpr: thenExpr, elseExpr: elseExpr}, nil
}

func (p *filterParser) parseOr() (filterNode, error) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == tokOr {
		p.next()
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		left = &logicNode{op: tokOr, left: left, right: right}
	}
	return left, nil
}

func (p *filterParser) parseAnd() (filterNode, error) {
	left, err := p.parseCompare()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == tokAnd {
		p.next()
		right, err := p.parseCompare()
		if err != nil {
			return nil, err
		}
		left = &logicNode{op: tokAnd, left: left, right: right}
	}
	return left, nil
}

func (p *filterParser) parseCompare() (filterNode, error) {
	left, err := p.parseAdditive()
	if err != nil {
		return nil, err
	}
	for {
		t := p.peek()
		switch {
		case t.kind == tokEQ || t.kind == tokNE || t.kind == tokLT || t.kind == tokLE || t.kind == tokGT || t.kind == tokGE:
			p.next()
			right, err := p.parseAdditive()
			if err != nil {
				return nil, err
			}
			left = &cmpNode{op: t.text, left: left, right: right}
		case t.kind == tokIdent && t.text == "contains":
			p.next()
			right, err := p.parseAdditive()
			if err != nil {
				return nil, err
			}
			left = &cmpNode{op: "contains", left: left, right: right}
		default:
			return left, nil
		}
	}
}

func (p *filterParser) parseAdditive() (filterNode, error) {
	left, err := p.parseUnary()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == tokPlus || p.peek().kind == tokMinus {
		op := p.next().kind
		right, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		left = &addNode{op: op, left: left, right: right}
	}
	return left, nil
}

func (p *filterParser) parseUnary() (filterNode, error) {
	if p.peek().kind == tokNot {
		p.next()
		inner, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return &notNode{inner: inner}, nil
	}
	if p.peek().kind == tokMinus {
		p.next()
		inner, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return &negNode{inner: inner}, nil
	}
	return p.parsePostfix()
}

func (p *filterParser) parsePostfix() (filterNode, error) {
	node, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}
	for {
		switch p.peek().kind {
		case tokLBracket:
			p.next()
			var lo, hi filterNode
			if p.peek().kind != tokColon {
				lo, err = p.parseExpr()
				if err != nil {
					return nil, err
				}
			}
			if p.peek().kind == tokColon {
				p.next()
				if p.peek().kind != tokRBracket {
					hi, err = p.parseExpr()
					if err != nil {
						return nil, err
					}
				}
				if _, err := p.expect(tokRBracket); err != nil {
					return nil, err
				}
				node = &sliceNode{target: node, lo: lo, hi: hi}
			} else {
				if _, err := p.expect(tokRBracket); err != nil {
					return nil, err
				}
				node = &indexNode{target: node, idx: lo}
			}
		case tokDot:
			p.next()
			member, err := p.expect(tokIdent)
			if err != nil {
				return nil, err
			}
			ident, ok := node.(*identNode)
			if !ok || ident.name != "filter" {
				return nil, fmt.Errorf("unsupported member access %q", member.text)
			}
			node = &identNode{name: member.text}
		case tokLParen:
			p.next()
			var args []filterNode
			if p.peek().kind != tokRParen {
				for {
					arg, err := p.parseExpr()
					if err != nil {
						return nil, err
					}
					args = append(args, arg)
					if p.peek().kind != tokComma {
						break
					}
					p.next()
				}
			}
			if _, err := p.expect(tokRParen); err != nil {
				return nil, err
			}
			ident, ok := node.(*identNode)
			if !ok {
				return nil, fmt.Errorf("call target must be a function name")
			}
			node, err = compileCallNode(ident.name, args)
			if err != nil {
				return nil, err
			}
		default:
			return node, nil
		}
	}
}

func (p *filterParser) parsePrimary() (filterNode, error) {
	t := p.next()
	switch t.kind {
	case tokString:
		return &litNode{val: t.text}, nil
	case tokInt:
		n, err := strconv.Atoi(t.text)
		if err != nil {
			return nil, err
		}
		return &litNode{val: n}, nil
	case tokFloat:
		f, err := strconv.ParseFloat(t.text, 64)
		if err != nil {
			return nil, err
		}
		return &litNode{val: f}, nil
	case tokIdent:
		switch t.text {
		case "true":
			return &litNode{val: true}, nil
		case "false":
			return &litNode{val: false}, nil
		default:
			return &identNode{name: t.text}, nil
		}
	case tokLParen:
		inner, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(tokRParen); err != nil {
			return nil, err
		}
		return inner, nil
	case tokLBracket:
		var items []filterNode
		for p.peek().kind != tokRBracket {
			item, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			items = append(items, item)
			if p.peek().kind != tokComma {
				break
			}
			p.next()
		}
		if _, err := p.expect(tokRBracket); err != nil {
			return nil, err
		}
		return &arrayNode{items: items}, nil
	default:
		return nil, fmt.Errorf("unexpected token %q", t.text)
	}
}

type filterNode interface {
	eval(ctx *filterContext, vars *map[string]any) (any, error)
}

type litNode struct{ val any }

func (n *litNode) eval(*filterContext, *map[string]any) (any, error) { return n.val, nil }

type identNode struct{ name string }

func (n *identNode) eval(ctx *filterContext, vars *map[string]any) (any, error) {
	if *vars != nil {
		if v, ok := (*vars)[n.name]; ok {
			return v, nil
		}
	}
	switch n.name {
	case "finding", "attributes":
		return n.name, nil
	default:
		return nil, fmt.Errorf("unknown identifier %q", n.name)
	}
}

type letNode struct {
	name string
	val  filterNode
	body filterNode
}

func (n *letNode) eval(ctx *filterContext, vars *map[string]any) (any, error) {
	v, err := n.val.eval(ctx, vars)
	if err != nil {
		return nil, err
	}
	if n.name != "_" {
		if *vars == nil {
			*vars = make(map[string]any, 8)
		}
		(*vars)[n.name] = v
	}
	return n.body.eval(ctx, vars)
}

type ternaryNode struct {
	cond, thenExpr, elseExpr filterNode
}

func (n *ternaryNode) eval(ctx *filterContext, vars *map[string]any) (any, error) {
	c, err := n.cond.eval(ctx, vars)
	if err != nil {
		return nil, err
	}
	b, ok := c.(bool)
	if !ok {
		return nil, fmt.Errorf("ternary condition is %T, want bool", c)
	}
	if b {
		return n.thenExpr.eval(ctx, vars)
	}
	return n.elseExpr.eval(ctx, vars)
}

type logicNode struct {
	op          tokKind
	left, right filterNode
}

func (n *logicNode) eval(ctx *filterContext, vars *map[string]any) (any, error) {
	lv, err := n.left.eval(ctx, vars)
	if err != nil {
		return nil, err
	}
	lb, ok := lv.(bool)
	if !ok {
		return nil, fmt.Errorf("logical operand is %T, want bool", lv)
	}
	if n.op == tokOr && lb {
		return true, nil
	}
	if n.op == tokAnd && !lb {
		return false, nil
	}
	rv, err := n.right.eval(ctx, vars)
	if err != nil {
		return nil, err
	}
	rb, ok := rv.(bool)
	if !ok {
		return nil, fmt.Errorf("logical operand is %T, want bool", rv)
	}
	return rb, nil
}

type notNode struct{ inner filterNode }

func (n *notNode) eval(ctx *filterContext, vars *map[string]any) (any, error) {
	v, err := n.inner.eval(ctx, vars)
	if err != nil {
		return nil, err
	}
	b, ok := v.(bool)
	if !ok {
		return nil, fmt.Errorf("negation operand is %T, want bool", v)
	}
	return !b, nil
}

type negNode struct{ inner filterNode }

func (n *negNode) eval(ctx *filterContext, vars *map[string]any) (any, error) {
	v, err := n.inner.eval(ctx, vars)
	if err != nil {
		return nil, err
	}
	switch x := v.(type) {
	case int:
		return -x, nil
	case float64:
		return -x, nil
	default:
		return nil, fmt.Errorf("unary minus on %T", v)
	}
}

type cmpNode struct {
	op          string
	left, right filterNode
}

func (n *cmpNode) eval(ctx *filterContext, vars *map[string]any) (any, error) {
	lv, err := n.left.eval(ctx, vars)
	if err != nil {
		return nil, err
	}
	rv, err := n.right.eval(ctx, vars)
	if err != nil {
		return nil, err
	}
	if n.op == "contains" {
		ls, lok := lv.(string)
		rs, rok := rv.(string)
		if !lok || !rok {
			return nil, fmt.Errorf("contains requires string operands")
		}
		return strings.Contains(ls, rs), nil
	}
	if ls, lok := lv.(string); lok {
		rs, rok := rv.(string)
		if !rok {
			return nil, fmt.Errorf("cannot compare string with %T", rv)
		}
		switch n.op {
		case "==":
			return ls == rs, nil
		case "!=":
			return ls != rs, nil
		default:
			return nil, fmt.Errorf("unsupported string comparison %q", n.op)
		}
	}
	lf, lok := toFloat64(lv)
	rf, rok := toFloat64(rv)
	if !lok || !rok {
		return nil, fmt.Errorf("cannot compare %T and %T", lv, rv)
	}
	switch n.op {
	case "==":
		return lf == rf, nil
	case "!=":
		return lf != rf, nil
	case "<":
		return lf < rf, nil
	case "<=":
		return lf <= rf, nil
	case ">":
		return lf > rf, nil
	case ">=":
		return lf >= rf, nil
	default:
		return nil, fmt.Errorf("unknown comparison %q", n.op)
	}
}

type addNode struct {
	op          tokKind
	left, right filterNode
}

func (n *addNode) eval(ctx *filterContext, vars *map[string]any) (any, error) {
	lv, err := n.left.eval(ctx, vars)
	if err != nil {
		return nil, err
	}
	rv, err := n.right.eval(ctx, vars)
	if err != nil {
		return nil, err
	}
	if n.op == tokPlus {
		if ls, lok := lv.(string); lok {
			rs, rok := rv.(string)
			if !rok {
				return nil, fmt.Errorf("cannot concatenate string with %T", rv)
			}
			return ls + rs, nil
		}
	}
	li, lok := lv.(int)
	ri, rok := rv.(int)
	if lok && rok {
		if n.op == tokPlus {
			return li + ri, nil
		}
		return li - ri, nil
	}
	lf, lok := toFloat64(lv)
	rf, rok := toFloat64(rv)
	if lok && rok {
		if n.op == tokPlus {
			return lf + rf, nil
		}
		return lf - rf, nil
	}
	return nil, fmt.Errorf("cannot apply arithmetic to %T and %T", lv, rv)
}

type indexNode struct {
	target, idx filterNode
}

func (n *indexNode) eval(ctx *filterContext, vars *map[string]any) (any, error) {
	if ident, ok := n.target.(*identNode); ok {
		if ident.name == "finding" {
			kv, err := n.idx.eval(ctx, vars)
			if err != nil {
				return nil, err
			}
			key, ok := kv.(string)
			if !ok {
				return nil, fmt.Errorf("finding index is %T, want string", kv)
			}
			switch key {
			case "secret":
				return ctx.secret, nil
			case "match":
				return ctx.match, nil
			case "line":
				return ctx.line, nil
			case "fragment_raw":
				return ctx.fragmentRaw, nil
			case "match_start_idx":
				return ctx.matchStartIdx, nil
			case "match_end_idx":
				return ctx.matchEndIdx, nil
			case "match_line_start_idx":
				return ctx.matchLineStartIdx, nil
			case "match_line_end_idx":
				return ctx.matchLineEndIdx, nil
			default:
				return "", nil
			}
		}
		if ident.name == "attributes" {
			// Tell scans message strings, never files, so path and other
			// source attributes are always empty.
			return "", nil
		}
	}
	tv, err := n.target.eval(ctx, vars)
	if err != nil {
		return nil, err
	}
	iv, err := n.idx.eval(ctx, vars)
	if err != nil {
		return nil, err
	}
	i, ok := iv.(int)
	if !ok {
		return nil, fmt.Errorf("index is %T, want int", iv)
	}
	ss, ok := tv.([]string)
	if !ok {
		return nil, fmt.Errorf("cannot index %T", tv)
	}
	if i < 0 || i >= len(ss) {
		return "", nil
	}
	return ss[i], nil
}

type sliceNode struct {
	target, lo, hi filterNode
}

func (n *sliceNode) eval(ctx *filterContext, vars *map[string]any) (any, error) {
	tv, err := n.target.eval(ctx, vars)
	if err != nil {
		return nil, err
	}
	var length int
	switch v := tv.(type) {
	case string:
		length = len(v)
	case []string:
		length = len(v)
	default:
		return nil, fmt.Errorf("cannot slice %T", tv)
	}
	lo, hi := 0, length
	if n.lo != nil {
		lv, err := n.lo.eval(ctx, vars)
		if err != nil {
			return nil, err
		}
		v, ok := lv.(int)
		if !ok {
			return nil, fmt.Errorf("slice lower bound is %T, want int", lv)
		}
		lo = clampIndex(v, length)
	}
	if n.hi != nil {
		hv, err := n.hi.eval(ctx, vars)
		if err != nil {
			return nil, err
		}
		v, ok := hv.(int)
		if !ok {
			return nil, fmt.Errorf("slice upper bound is %T, want int", hv)
		}
		hi = clampIndex(v, length)
	}
	if hi < lo {
		hi = lo
	}
	switch v := tv.(type) {
	case string:
		return v[lo:hi], nil
	case []string:
		return v[lo:hi], nil
	default:
		return nil, fmt.Errorf("cannot slice %T", tv)
	}
}

func clampIndex(i, length int) int {
	if i < 0 {
		return 0
	}
	if i > length {
		return length
	}
	return i
}

type arrayNode struct{ items []filterNode }

func (n *arrayNode) eval(ctx *filterContext, vars *map[string]any) (any, error) {
	out := make([]string, len(n.items))
	for i, item := range n.items {
		v, err := item.eval(ctx, vars)
		if err != nil {
			return nil, err
		}
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("array element is %T, want string", v)
		}
		out[i] = s
	}
	return out, nil
}

func constStringSlice(node filterNode) ([]string, bool) {
	arr, ok := node.(*arrayNode)
	if !ok {
		return nil, false
	}
	out := make([]string, len(arr.items))
	for i, item := range arr.items {
		lit, ok := item.(*litNode)
		if !ok {
			return nil, false
		}
		s, ok := lit.val.(string)
		if !ok {
			return nil, false
		}
		out[i] = s
	}
	return out, true
}

func compileJoinedRegex(patterns []string) (*regexp.Regexp, error) {
	if len(patterns) == 0 {
		return nil, nil
	}
	var sb strings.Builder
	for i, p := range patterns {
		if i > 0 {
			sb.WriteByte('|')
		}
		sb.WriteString("(?:")
		sb.WriteString(p)
		sb.WriteByte(')')
	}
	return regexp.Compile(sb.String())
}

func compileContainsTrie(terms []string) *ahocorasick.Matcher {
	seen := make(map[string]struct{}, len(terms))
	unique := make([]string, 0, len(terms))
	for _, term := range terms {
		lower := strings.ToLower(term)
		if lower == "" {
			continue
		}
		if _, ok := seen[lower]; ok {
			continue
		}
		seen[lower] = struct{}{}
		unique = append(unique, lower)
	}
	if len(unique) == 0 {
		return nil
	}
	return ahocorasick.CompileStrings(unique)
}

func compileCallNode(name string, args []filterNode) (filterNode, error) {
	switch name {
	case "matchesAny":
		if len(args) != 2 {
			return nil, fmt.Errorf("matchesAny expects 2 arguments")
		}
		patterns, ok := constStringSlice(args[1])
		if !ok {
			return nil, fmt.Errorf("matchesAny requires a constant pattern list")
		}
		re, err := compileJoinedRegex(patterns)
		if err != nil {
			return nil, fmt.Errorf("matchesAny regex: %w", err)
		}
		return &matchesAnyNode{target: args[0], re: re}, nil
	case "containsAny":
		if len(args) != 2 {
			return nil, fmt.Errorf("containsAny expects 2 arguments")
		}
		terms, ok := constStringSlice(args[1])
		if !ok {
			return nil, fmt.Errorf("containsAny requires a constant term list")
		}
		return &containsAnyNode{target: args[0], trie: compileContainsTrie(terms)}, nil
	case "findMatch":
		if len(args) != 2 {
			return nil, fmt.Errorf("findMatch expects 2 arguments")
		}
		lit, ok := args[1].(*litNode)
		if !ok {
			return nil, fmt.Errorf("findMatch requires a constant regex")
		}
		pat, ok := lit.val.(string)
		if !ok {
			return nil, fmt.Errorf("findMatch regex must be a string")
		}
		re, err := regexp.Compile(pat)
		if err != nil {
			return nil, fmt.Errorf("findMatch regex: %w", err)
		}
		return &findMatchNode{target: args[0], re: re}, nil
	case "entropy", "lower", "len", "tokenRatio", "failsTokenEfficiency", "setConfidence":
		if len(args) != 1 {
			return nil, fmt.Errorf("%s expects 1 argument", name)
		}
		return &callNode{name: name, args: args}, nil
	case "split", "join", "min", "max":
		if len(args) != 2 {
			return nil, fmt.Errorf("%s expects 2 arguments", name)
		}
		return &callNode{name: name, args: args}, nil
	default:
		return nil, fmt.Errorf("unknown filter function %q", name)
	}
}

type matchesAnyNode struct {
	target filterNode
	re     *regexp.Regexp
}

func (n *matchesAnyNode) eval(ctx *filterContext, vars *map[string]any) (any, error) {
	if n.re == nil {
		return false, nil
	}
	v, err := n.target.eval(ctx, vars)
	if err != nil {
		return nil, err
	}
	s, ok := v.(string)
	if !ok {
		return nil, fmt.Errorf("matchesAny target is %T, want string", v)
	}
	if s == "" {
		return false, nil
	}
	return n.re.MatchString(s), nil
}

type containsAnyNode struct {
	target filterNode
	trie   *ahocorasick.Matcher
}

func (n *containsAnyNode) eval(ctx *filterContext, vars *map[string]any) (any, error) {
	if n.trie == nil {
		return false, nil
	}
	v, err := n.target.eval(ctx, vars)
	if err != nil {
		return nil, err
	}
	s, ok := v.(string)
	if !ok {
		return nil, fmt.Errorf("containsAny target is %T, want string", v)
	}
	if s == "" {
		return false, nil
	}
	return len(n.trie.FindAllString(strings.ToLower(s))) > 0, nil
}

type findMatchNode struct {
	target filterNode
	re     *regexp.Regexp
}

func (n *findMatchNode) eval(ctx *filterContext, vars *map[string]any) (any, error) {
	v, err := n.target.eval(ctx, vars)
	if err != nil {
		return nil, err
	}
	s, ok := v.(string)
	if !ok {
		return nil, fmt.Errorf("findMatch target is %T, want string", v)
	}
	return n.re.FindString(s), nil
}

type callNode struct {
	name string
	args []filterNode
}

func (n *callNode) eval(ctx *filterContext, vars *map[string]any) (any, error) {
	switch n.name {
	case "entropy":
		s, err := evalString(n.args[0], ctx, vars)
		if err != nil {
			return nil, err
		}
		return shannonEntropy(s), nil
	case "lower":
		s, err := evalString(n.args[0], ctx, vars)
		if err != nil {
			return nil, err
		}
		return strings.ToLower(s), nil
	case "len":
		v, err := n.args[0].eval(ctx, vars)
		if err != nil {
			return nil, err
		}
		switch x := v.(type) {
		case string:
			return len(x), nil
		case []string:
			return len(x), nil
		default:
			return nil, fmt.Errorf("len unsupported on %T", v)
		}
	case "split":
		s, err := evalString(n.args[0], ctx, vars)
		if err != nil {
			return nil, err
		}
		sep, err := evalString(n.args[1], ctx, vars)
		if err != nil {
			return nil, err
		}
		return strings.Split(s, sep), nil
	case "join":
		v, err := n.args[0].eval(ctx, vars)
		if err != nil {
			return nil, err
		}
		ss, ok := v.([]string)
		if !ok {
			return nil, fmt.Errorf("join expects []string, got %T", v)
		}
		sep, err := evalString(n.args[1], ctx, vars)
		if err != nil {
			return nil, err
		}
		return strings.Join(ss, sep), nil
	case "min", "max":
		a, err := evalInt(n.args[0], ctx, vars)
		if err != nil {
			return nil, err
		}
		b, err := evalInt(n.args[1], ctx, vars)
		if err != nil {
			return nil, err
		}
		if n.name == "min" {
			return min(a, b), nil
		}
		return max(a, b), nil
	case "tokenRatio":
		// BPE token-efficiency filtering requires tiktoken-go; returning 0
		// keeps scanning fail-closed (never suppresses a match via tokenRatio >= X).
		return 0.0, nil
	case "failsTokenEfficiency":
		// Fail-closed without tiktoken-go: never suppress a candidate secret.
		return false, nil
	case "setConfidence":
		// Tell scans at all confidence levels, so confidence annotations are a no-op.
		return "", nil
	default:
		return nil, fmt.Errorf("unknown filter function %q", n.name)
	}
}

func evalString(node filterNode, ctx *filterContext, vars *map[string]any) (string, error) {
	v, err := node.eval(ctx, vars)
	if err != nil {
		return "", err
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("expected string, got %T", v)
	}
	return s, nil
}

func evalInt(node filterNode, ctx *filterContext, vars *map[string]any) (int, error) {
	v, err := node.eval(ctx, vars)
	if err != nil {
		return 0, err
	}
	i, ok := v.(int)
	if !ok {
		return 0, fmt.Errorf("expected int, got %T", v)
	}
	return i, nil
}

func toFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	default:
		return 0, false
	}
}

// shannonEntropy computes Shannon entropy in bits per character, matching
// Betterleaks' formula (len(data) denominator).
func shannonEntropy(data string) float64 {
	if data == "" {
		return 0
	}
	counts := make(map[rune]int, len(data))
	for _, ch := range data {
		counts[ch]++
	}
	invLength := 1.0 / float64(len(data))
	var entropy float64
	for _, count := range counts {
		freq := float64(count) * invLength
		entropy -= freq * math.Log2(freq)
	}
	return entropy
}
