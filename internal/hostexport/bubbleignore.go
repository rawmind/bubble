package hostexport

import "strings"

type rsyncRule struct {
	include  bool
	dirOnly  bool
	anchored bool
	contents bool
	depth    int
	plain    string
	tokens   []globToken
}

type tokenKind byte

const (
	oneOf tokenKind = iota
	anyByte
	anyByteOrGiveUp
	star
	doubleStar
)

type globToken struct {
	kind tokenKind
	set  [256]bool
}

type matchResult byte

const (
	noMatch matchResult = iota
	matched
	giveUp
)

type RuleSet struct {
	rules []rsyncRule
}

func NewRuleSet(rules []string) RuleSet {
	var includes, excludes []rsyncRule
	for _, raw := range rules {
		pattern, include := strings.CutPrefix(raw, "!")
		list := &excludes
		if include {
			list = &includes
		}
		if rest, ok := strings.CutPrefix(pattern, "- "); ok {
			pattern, include = rest, false
		} else if rest, ok := strings.CutPrefix(pattern, "+ "); ok {
			pattern, include = rest, true
		}
		r, ok := compileRsyncPattern(pattern)
		if !ok {
			continue
		}
		r.include = include
		*list = append(*list, r)
	}
	return RuleSet{rules: append(includes, excludes...)}
}

func (rs RuleSet) Empty() bool { return len(rs.rules) == 0 }

func compileRsyncPattern(pattern string) (rsyncRule, bool) {
	var r rsyncRule
	pattern, r.dirOnly = strings.CutSuffix(pattern, "/")
	pattern, r.anchored = strings.CutPrefix(pattern, "/")
	if !r.dirOnly {
		pattern, r.contents = strings.CutSuffix(pattern, "/***")
	}
	if pattern == "" {
		return r, false
	}
	r.depth = strings.Count(pattern, "/")
	if r.depth > 0 && !r.contents && strings.Contains(pattern, "**") {
		r.anchored = true
	}
	if !strings.ContainsAny(pattern, "*?[") {
		r.plain = pattern
		return r, true
	}
	var ok bool
	r.tokens, ok = parseGlob(pattern)
	return r, ok
}

var posixClasses = map[string]func(c byte) bool{
	"alnum":  func(c byte) bool { return isAlpha(c) || isDigit(c) },
	"alpha":  isAlpha,
	"blank":  func(c byte) bool { return c == ' ' || c == '\t' },
	"cntrl":  func(c byte) bool { return c < ' ' || c == 0x7f },
	"digit":  isDigit,
	"graph":  func(c byte) bool { return c > ' ' && c < 0x7f },
	"lower":  func(c byte) bool { return c >= 'a' && c <= 'z' },
	"print":  func(c byte) bool { return c >= ' ' && c < 0x7f },
	"punct":  func(c byte) bool { return c > ' ' && c < 0x7f && !isAlpha(c) && !isDigit(c) },
	"space":  func(c byte) bool { return c == ' ' || (c >= '\t' && c <= '\r') },
	"upper":  func(c byte) bool { return c >= 'A' && c <= 'Z' },
	"xdigit": func(c byte) bool { return isDigit(c) || (c|0x20 >= 'a' && c|0x20 <= 'f') },
}

func isAlpha(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func parseBracket(p string) (set [256]bool, end int, closed, ok bool) {
	i := 0
	negate := i < len(p) && (p[i] == '!' || p[i] == '^')
	if negate {
		i++
	}
	next := func() byte {
		if p[i] == '\\' && i+1 < len(p) {
			i++
		}
		i++
		return p[i-1]
	}
	for first := true; i < len(p); first = false {
		if p[i] == ']' && !first {
			for c := range set {
				set[c] = set[c] != negate && c != '/'
			}
			return set, i + 1, true, true
		}
		if p[i] == '/' {
			return set, 0, true, false
		}
		if strings.HasPrefix(p[i:], "[:") {
			if j := strings.Index(p[i+2:], ":]"); j >= 0 {
				if in, known := posixClasses[p[i+2:i+2+j]]; known {
					for c := range set {
						set[c] = set[c] || in(byte(c))
					}
					i += j + 4
					continue
				}
			}
		}
		lo := next()
		hi := lo
		if i+1 < len(p) && p[i] == '-' && p[i+1] != ']' {
			i++
			hi = next()
		}
		for c := int(lo); c <= int(hi); c++ {
			set[c] = true
		}
	}
	return set, 0, false, true
}

func parseGlob(p string) ([]globToken, bool) {
	var tokens []globToken
	literal := func(c byte) {
		t := globToken{kind: oneOf}
		t.set[c] = true
		tokens = append(tokens, t)
	}
	for i := 0; i < len(p); i++ {
		switch c := p[i]; {
		case strings.HasPrefix(p[i:], "**"):
			tokens = append(tokens, globToken{kind: doubleStar})
			for i+1 < len(p) && p[i+1] == '*' {
				i++
			}
		case c == '*':
			if last := len(tokens) - 1; last < 0 || tokens[last].kind != star {
				tokens = append(tokens, globToken{kind: star})
			}
		case c == '?':
			switch last := len(tokens) - 1; {
			case last >= 0 && tokens[last].kind == star:
				tokens[last].kind = anyByteOrGiveUp
				tokens = append(tokens, globToken{kind: star})
			case last >= 0 && (tokens[last].kind == anyByte || tokens[last].kind == anyByteOrGiveUp):
				tokens = append(tokens, globToken{kind: anyByteOrGiveUp})
			default:
				tokens = append(tokens, globToken{kind: anyByte})
			}
		case c == '[':
			set, end, closed, ok := parseBracket(p[i+1:])
			if !ok {
				return nil, false
			}
			if !closed {
				literal(c)
				continue
			}
			tokens = append(tokens, globToken{kind: oneOf, set: set})
			i += end
		case c == '\\' && i+1 < len(p):
			i++
			literal(p[i])
		default:
			literal(c)
		}
	}
	return tokens, true
}

func (r rsyncRule) matchGlob(name string) bool {
	width := len(name) + 1
	known := make([]bool, (len(r.tokens)+1)*width)
	results := make([]matchResult, len(known))
	var match func(t, n int) matchResult
	step := func(t, n int) matchResult {
		if t == len(r.tokens) {
			switch {
			case n == len(name):
				return matched
			case name[n] != '/':
				return noMatch
			case r.contents:
				return matched
			}
			return giveUp
		}
		token := r.tokens[t]
		switch token.kind {
		case oneOf, anyByte, anyByteOrGiveUp:
			switch {
			case n == len(name):
				return noMatch
			case token.set[name[n]], token.kind != oneOf && name[n] != '/':
				return match(t+1, n+1)
			case token.kind == anyByteOrGiveUp:
				return giveUp
			}
			return noMatch
		}
		if t == len(r.tokens)-1 {
			if token.kind == doubleStar || r.contents || !strings.Contains(name[n:], "/") {
				return matched
			}
			return giveUp
		}
		for ; ; n++ {
			if got := match(t+1, n); got != noMatch {
				return got
			}
			if n == len(name) || (token.kind == star && name[n] == '/') {
				return noMatch
			}
		}
	}
	match = func(t, n int) matchResult {
		at := t*width + n
		if !known[at] {
			results[at] = step(t, n)
			known[at] = true
		}
		return results[at]
	}
	return match(0, 0) == matched
}

func (r rsyncRule) matches(name string) bool {
	if r.plain != "" {
		return r.matchPlain(name)
	}
	if r.anchored {
		return r.matchGlob(name)
	}
	depth := strings.Count(name, "/")
	for ; depth >= r.depth; depth-- {
		if (r.contents || depth == r.depth) && r.matchGlob(name) {
			return true
		}
		_, name, _ = strings.Cut(name, "/")
	}
	return false
}

func (r rsyncRule) matchPlain(name string) bool {
	if !r.contents {
		return name == r.plain || (!r.anchored && strings.HasSuffix(name, "/"+r.plain))
	}
	at := strings.Index(name, r.plain)
	if at < 0 || (at > 0 && (r.anchored || name[at-1] != '/')) {
		return false
	}
	end := at + len(r.plain)
	return end == len(name) || name[end] == '/'
}

func (rs RuleSet) matchOne(name string, dir bool) (excluded, found bool) {
	for _, r := range rs.rules {
		if (dir || !r.dirOnly) && r.matches(name) {
			return !r.include, true
		}
	}
	return false, false
}

func (rs RuleSet) Hides(name string) bool {
	if len(rs.rules) == 0 {
		return false
	}
	for i := 0; i < len(name); i++ {
		if name[i] != '/' {
			continue
		}
		if excluded, _ := rs.matchOne(name[:i], true); excluded {
			return true
		}
	}
	excluded, _ := rs.matchOne(name, false)
	return excluded
}

func SameRules(a, b []string) bool {
	clean := func(rules []string) []string {
		var out []string
		for _, r := range rules {
			r = strings.TrimSpace(r)
			if r == "" || strings.HasPrefix(r, "#") {
				continue
			}
			out = append(out, r)
		}
		return out
	}
	x, y := clean(a), clean(b)
	if len(x) != len(y) {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}
