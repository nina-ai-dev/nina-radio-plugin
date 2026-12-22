package plugin

import "strconv"

// A small JSON writer: the module carries no encoding/json (ABI.md: no frameworks in a module; Nina's json facility
// reads, this writes what it answers).

type obj struct{ b []byte }

func newObj() *obj { return &obj{b: []byte{'{'}} }

func (o *obj) key(k string) *obj {
	if len(o.b) > 1 {
		o.b = append(o.b, ',')
	}
	o.b = strconv.AppendQuote(o.b, k)
	o.b = append(o.b, ':')
	return o
}

func (o *obj) str(k, v string) *obj { o.key(k); o.b = appendString(o.b, v); return o }

// opt is a string member left out when empty.
func (o *obj) opt(k, v string) *obj {
	if v == "" {
		return o
	}
	return o.str(k, v)
}

func (o *obj) num(k string, v int) *obj {
	o.key(k)
	o.b = strconv.AppendInt(o.b, int64(v), 10)
	return o
}

func (o *obj) raw(k string, v []byte) *obj { o.key(k); o.b = append(o.b, v...); return o }

func (o *obj) yes(k string) *obj { o.key(k); o.b = append(o.b, "true"...); return o }

func (o *obj) done() []byte { return append(o.b, '}') }

// appendString is a JSON string: quotes, backslashes and control characters escaped; UTF-8 kept as it is.
func appendString(b []byte, s string) []byte {
	const hex = "0123456789abcdef"
	b = append(b, '"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"' || c == '\\':
			b = append(b, '\\', c)
		case c == '\n':
			b = append(b, '\\', 'n')
		case c < 0x20:
			b = append(b, '\\', 'u', '0', '0', hex[c>>4], hex[c&15])
		default:
			b = append(b, c)
		}
	}
	return append(b, '"')
}
