package calico

import (
	"errors"
	"slices"
	"strings"
)

// A selector of Calico's policy language, read only as far as needed to decide
// whether it may select a Pod. Whatever is not understood selects.

var errSyntax = errors.New("calico: selector not understood")

const maxDepth = 32

type parser struct {
	tokens []token
	at     int
	depth  int
	labels map[string]string
	keys   []string // the labels that the selector looks at
}

type token struct {
	text   string
	quoted bool
}

func lex(s string) ([]token, error) {
	var out []token
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '\'' || c == '"':
			end := strings.IndexByte(s[i+1:], c)
			if end < 0 {
				return nil, errSyntax
			}
			out = append(out, token{text: s[i+1 : i+1+end], quoted: true})
			i += end + 2
		case strings.HasPrefix(s[i:], "&&") || strings.HasPrefix(s[i:], "||") ||
			strings.HasPrefix(s[i:], "==") || strings.HasPrefix(s[i:], "!="):
			out = append(out, token{text: s[i : i+2]})
			i += 2
		case strings.IndexByte("!(){},", c) >= 0:
			out = append(out, token{text: string(c)})
			i++
		case word(c):
			j := i + 1
			for j < len(s) && word(s[j]) {
				j++
			}
			out = append(out, token{text: s[i:j]})
			i = j
		default:
			return nil, errSyntax
		}
	}
	return out, nil
}

func word(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
		c == '_' || c == '-' || c == '.' || c == '/'
}

func (p *parser) next() token {
	if p.at >= len(p.tokens) {
		return token{}
	}
	t := p.tokens[p.at]
	p.at++
	return t
}

func (p *parser) is(text string) bool {
	if p.at < len(p.tokens) && !p.tokens[p.at].quoted && p.tokens[p.at].text == text {
		p.at++
		return true
	}
	return false
}

func (p *parser) or() (bool, error) {
	v, err := p.and()
	for err == nil && p.is("||") {
		var w bool
		w, err = p.and()
		v = v || w
	}
	return v, err
}

func (p *parser) and() (bool, error) {
	v, err := p.unary()
	for err == nil && p.is("&&") {
		var w bool
		w, err = p.unary()
		v = v && w
	}
	return v, err
}

func (p *parser) unary() (bool, error) {
	if p.depth++; p.depth > maxDepth {
		return false, errSyntax
	}
	defer func() { p.depth-- }()
	switch {
	case p.is("!"):
		v, err := p.unary()
		return !v, err
	case p.is("("):
		v, err := p.or()
		if err == nil && !p.is(")") {
			err = errSyntax
		}
		return v, err
	}
	return p.atom()
}

func (p *parser) atom() (bool, error) {
	name := p.next()
	if name.quoted || name.text == "" || !word(name.text[0]) {
		return false, errSyntax
	}
	if p.is("(") {
		var arg string
		if !p.is(")") {
			arg = p.next().text
			if !p.is(")") {
				return false, errSyntax
			}
		}
		if name.text == "has" {
			p.keys = append(p.keys, arg)
		}
		_, has := p.labels[arg]
		switch {
		case name.text == "all" && arg == "":
			return true, nil
		case name.text == "global" && arg == "":
			return false, nil
		case name.text == "has" && arg != "":
			return has, nil
		}
		return false, errSyntax
	}
	p.keys = append(p.keys, name.text)
	value, present := p.labels[name.text]
	switch {
	case p.is("=="), p.is("!="):
		negated := p.tokens[p.at-1].text == "!="
		v := p.next()
		if !v.quoted {
			return false, errSyntax
		}
		return (present && value == v.text) != negated, nil
	case p.is("in"):
		set, err := p.set()
		return present && slices.Contains(set, value), err
	case p.is("not"):
		if !p.is("in") {
			return false, errSyntax
		}
		set, err := p.set()
		return !present || !slices.Contains(set, value), err
	case p.is("contains"):
		v := p.next()
		if !v.quoted {
			return false, errSyntax
		}
		return present && strings.Contains(value, v.text), nil
	case p.is("starts"), p.is("ends"):
		starts := p.tokens[p.at-1].text == "starts"
		if !p.is("with") {
			return false, errSyntax
		}
		v := p.next()
		if !v.quoted {
			return false, errSyntax
		}
		if starts {
			return present && strings.HasPrefix(value, v.text), nil
		}
		return present && strings.HasSuffix(value, v.text), nil
	}
	return false, errSyntax
}

func (p *parser) set() ([]string, error) {
	if !p.is("{") {
		return nil, errSyntax
	}
	var out []string
	for !p.is("}") {
		v := p.next()
		if !v.quoted {
			return nil, errSyntax
		}
		out = append(out, v.text)
		p.is(",")
	}
	return out, nil
}

// evaluate applies a selector to labels, and returns the labels it looked at.
// An empty selector selects everything.
func evaluate(selector string, labels map[string]string) (bool, []string, error) {
	tokens, err := lex(selector)
	if err != nil {
		return false, nil, err
	}
	if len(tokens) == 0 {
		return true, nil, nil
	}
	p := &parser{tokens: tokens, labels: labels}
	v, err := p.or()
	if err == nil && p.at != len(p.tokens) {
		err = errSyntax
	}
	return v, p.keys, err
}

// mayMatch reports whether a selector selects the labels, or may: one that is
// not understood, or that looks at what is not known here, counts.
func mayMatch(selector string, labels map[string]string) bool {
	v, keys, err := evaluate(selector, labels)
	if v || err != nil {
		return true
	}
	return slices.ContainsFunc(keys, func(key string) bool {
		if _, known := labels[key]; known {
			return false
		}
		// The labels of service accounts are not read, and which labels Calico
		// makes up itself is not known beyond those that are set here.
		return strings.HasPrefix(key, "pcsa.") || strings.Contains(key, "projectcalico.org")
	})
}
