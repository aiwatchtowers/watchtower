// Package dbshell holds the pure parts of `watchtower db shell`: the
// statement splitter, the dot-command parser and the result formatter. It
// opens no database; cmd/db_shell.go wires it to one.
package dbshell

import "strings"

// token is a lexical class of the splitter, the classes SQLite's
// sqlite3_complete uses.
type token int

const (
	tkSemi token = iota
	tkWS
	tkOther
	tkExplain
	tkCreate
	tkTemp
	tkTrigger
	tkEnd
)

// The states of sqlite3_complete's machine.
const (
	stInvalid = iota
	stStart
	stNormal
	stExplain
	stCreate
	stTrigger
	stSemi
	stEnd
)

// trans is sqlite3_complete's transition table: trans[state][token]. A
// semicolon ends a statement when it moves the machine to stStart, so the
// semicolons inside a CREATE TRIGGER … BEGIN … END body do not.
var trans = [8][8]int{
	//              SEMI     WS         OTHER      EXPLAIN    CREATE     TEMP       TRIGGER    END
	stInvalid: {stStart, stInvalid, stNormal, stExplain, stCreate, stNormal, stNormal, stNormal},
	stStart:   {stStart, stStart, stNormal, stExplain, stCreate, stNormal, stNormal, stNormal},
	stNormal:  {stStart, stNormal, stNormal, stNormal, stNormal, stNormal, stNormal, stNormal},
	stExplain: {stStart, stExplain, stExplain, stNormal, stCreate, stNormal, stNormal, stNormal},
	stCreate:  {stStart, stCreate, stNormal, stNormal, stNormal, stCreate, stTrigger, stNormal},
	stTrigger: {stSemi, stTrigger, stTrigger, stTrigger, stTrigger, stTrigger, stTrigger, stTrigger},
	stSemi:    {stSemi, stSemi, stTrigger, stTrigger, stTrigger, stTrigger, stTrigger, stEnd},
	stEnd:     {stStart, stEnd, stTrigger, stTrigger, stTrigger, stTrigger, stTrigger, stTrigger},
}

// Split cuts src into its complete statements, each trimmed and ending with
// its `;`, and returns what follows the last one as rest. A `;` inside a
// quoted string or identifier ('…', "…", `…`, […]), a `--` or `/* */`
// comment, or a trigger body does not end a statement. Statements holding
// nothing but whitespace and comments are dropped. rest is src's tail as
// written (a statement still being typed, or an open quote or comment), or
// "" when that tail is only whitespace and closed comments.
func Split(src string) (stmts []string, rest string) {
	state := stInvalid
	start := 0
	content := false
	for i := 0; i < len(src); {
		tk, next, closed := lex(src, i)
		if !closed {
			return stmts, src[start:]
		}
		state = trans[state][tk]
		switch {
		case tk == tkSemi && state == stStart:
			if content {
				stmts = append(stmts, strings.TrimSpace(src[start:next]))
			}
			start, content = next, false
		case tk != tkWS:
			content = true
		}
		i = next
	}
	if !content {
		return stmts, ""
	}
	return stmts, src[start:]
}

// lex reads the token at src[i:]; next is the index after it, and closed
// is false for a quote or block comment that src does not close.
func lex(src string, i int) (tk token, next int, closed bool) {
	c := src[i]
	switch {
	case c == ';':
		return tkSemi, i + 1, true
	case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v':
		return tkWS, i + 1, true
	case c == '-' && strings.HasPrefix(src[i:], "--"):
		if j := strings.IndexByte(src[i:], '\n'); j >= 0 {
			return tkWS, i + j + 1, true
		}
		return tkWS, len(src), true
	case c == '/' && strings.HasPrefix(src[i:], "/*"):
		j := strings.Index(src[i+2:], "*/")
		if j < 0 {
			return tkWS, len(src), false
		}
		return tkWS, i + 2 + j + 2, true
	case c == '\'' || c == '"' || c == '`' || c == '[':
		end := c
		if c == '[' {
			end = ']'
		}
		// A doubled quote inside is two quoted runs back to back: the same
		// token class, so it needs no special case.
		j := strings.IndexByte(src[i+1:], end)
		if j < 0 {
			return tkOther, len(src), false
		}
		return tkOther, i + 1 + j + 1, true
	case isIDChar(c):
		j := i
		for j < len(src) && isIDChar(src[j]) {
			j++
		}
		return keyword(src[i:j]), j, true
	}
	return tkOther, i + 1, true
}

// isIDChar: a byte of an identifier or keyword (any byte of a multi-byte
// UTF-8 character counts, as in SQLite).
func isIDChar(c byte) bool {
	return c >= 0x80 || c == '_' || c == '$' ||
		(c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func keyword(w string) token {
	switch strings.ToLower(w) {
	case "explain":
		return tkExplain
	case "create":
		return tkCreate
	case "temp", "temporary":
		return tkTemp
	case "trigger":
		return tkTrigger
	case "end":
		return tkEnd
	}
	return tkOther
}

// SetsQueryOnly reports whether stmt is (or holds) a PRAGMA naming
// query_only, in any spelling SQLite takes for a pragma name (bare, quoted
// or a string, any case, with a schema prefix). The read-only shell refuses
// such a statement: `PRAGMA query_only = 0` would lift the read-only handle.
func SetsQueryOnly(stmt string) bool {
	pragma, named := false, false
	for i := 0; i < len(stmt); {
		tk, next, _ := lex(stmt, i)
		word := stmt[i:next]
		if tk != tkWS && tk != tkSemi {
			if strings.EqualFold(word, "pragma") {
				pragma = true
			}
			if strings.EqualFold(unquote(word), "query_only") {
				named = true
			}
		}
		i = next
	}
	return pragma && named
}

// unquote strips one layer of SQL quotes from a token.
func unquote(w string) string {
	if len(w) < 2 {
		return w
	}
	switch first, last := w[0], w[len(w)-1]; {
	case first == '[' && last == ']',
		(first == '\'' || first == '"' || first == '`') && last == first:
		return w[1 : len(w)-1]
	}
	return w
}
