// Package dbshell holds the pure parts of `watchtower db shell`: the
// statement splitter, the dot-command parser and the result formatter. It
// opens no database; cmd/db_shell.go wires it to one.
package dbshell

import (
	"errors"
	"strings"
)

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

// The statements Check refuses.
var (
	// ErrKeyPragma: the database key's pragmas (spec §11: no rekey).
	ErrKeyPragma = errors.New("db shell never runs the database key's pragmas (key, rekey, cipher_…)")
	// ErrPlaintextExport: an unencrypted copy (spec: no plaintext export).
	ErrPlaintextExport = errors.New("db shell never exports the database unencrypted (sqlcipher_export, ATTACH … KEY)")
	// ErrReadOnly: a statement only --write may run.
	ErrReadOnly = errors.New("db shell is read-only: rerun with --write to change the database")
)

// Check refuses, in every mode, a key pragma (key, hexkey, textkey, rekey,
// hexrekey, textrekey, kdf_iter, fast_kdf_iter, any cipher…), in either
// form (PRAGMA [schema.]name, or the pragma_name table-valued function),
// sqlcipher_export and ATTACH … KEY. With readOnly it also refuses a
// pragma naming query_only (which would lift the handle's query_only), a
// journal_mode or locking_mode assignment (on the read-only handle SQLite
// answers it with an I/O error that reads like corruption),
// VACUUM (VACUUM INTO creates its output file even on a read-only handle)
// and ATTACH (the engine opens every connection READWRITE|CREATE and a URI's
// mode=ro binds the main database only, so an ATTACHed file is created).
// A pragma name may be bare, quoted or a string, in any case. It is a
// statement-level guard over the shell's read-only open (db.OpenReadOnly),
// not a replacement for it.
func Check(stmt string, readOnly bool) error {
	w := words(stmt)
	attach := false
	for i, word := range w {
		// An identifier may be quoted "…", `…` or […], never '…' (a string).
		lower := strings.ToLower(word)
		if !strings.HasPrefix(word, "'") {
			lower = strings.ToLower(unquote(word))
		}
		bare := strings.ToLower(word)
		var name string
		switch {
		case bare == "pragma":
			name = pragmaName(w[i+1:])
		case strings.HasPrefix(lower, "pragma_"):
			name = strings.TrimPrefix(lower, "pragma_")
		}
		switch {
		case name != "" && keyPragma(name):
			return ErrKeyPragma
		case name == "query_only" && readOnly:
			return ErrReadOnly
		case (name == "journal_mode" || name == "locking_mode") && readOnly && pragmaAssigns(w[i+1:]):
			return ErrReadOnly
		case lower == "sqlcipher_export":
			return ErrPlaintextExport
		case bare == "attach":
			attach = true
		case bare == "key" && attach:
			return ErrPlaintextExport
		case bare == "vacuum" && readOnly:
			return ErrReadOnly
		}
	}
	if attach && readOnly {
		return ErrReadOnly
	}
	return nil
}

// pragmaName is the name of the pragma whose words (after PRAGMA) are w:
// the word after a schema prefix ("main" "." "name"), lower case, unquoted.
func pragmaName(w []string) string {
	if len(w) >= 3 && w[1] == "." {
		w = w[2:]
	}
	if len(w) == 0 {
		return ""
	}
	return strings.ToLower(unquote(w[0]))
}

// pragmaAssigns reports whether the pragma whose words (after PRAGMA) are w
// sets a value: its name is followed by "=" or "(".
func pragmaAssigns(w []string) bool {
	if len(w) >= 3 && w[1] == "." {
		w = w[2:]
	}
	return len(w) >= 2 && (w[1] == "=" || w[1] == "(")
}

func keyPragma(name string) bool {
	switch name {
	case "key", "hexkey", "textkey", "rekey", "hexrekey", "textrekey", "kdf_iter", "fast_kdf_iter":
		return true
	}
	return strings.HasPrefix(name, "cipher")
}

// words is stmt's tokens other than whitespace and comments, as written.
func words(stmt string) []string {
	var w []string
	for i := 0; i < len(stmt); {
		tk, next, _ := lex(stmt, i)
		if tk != tkWS {
			w = append(w, stmt[i:next])
		}
		i = next
	}
	return w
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
