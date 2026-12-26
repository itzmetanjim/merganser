package registry

import (
	"bytes"
	"encoding/binary"
	"time"
)

// A writer for the form in which Ruby programs keep objects, as the older
// parts of RubyGems want lists and descriptions in it.

type rbSymbol string

// rbUser is an object that its class writes as another one.
type rbUser struct {
	class string
	v     any
}

// rbDump is an object that its class writes as bytes.
type rbDump struct {
	class string
	b     []byte
}

type rbObject struct {
	class string
	vars  []any // names and values in turn
}

type rbPair struct{ k, v any }
type rbHash []rbPair

type marshaler struct {
	bytes.Buffer
	syms map[string]int
}

func rbMarshal(v any) []byte {
	m := &marshaler{syms: map[string]int{}}
	m.Write([]byte{4, 8})
	m.value(v)
	return m.Bytes()
}

func (m *marshaler) long(n int) {
	switch {
	case n == 0:
		m.WriteByte(0)
	case n > 0 && n < 123:
		m.WriteByte(byte(n + 5))
	case n < 0 && n > -124:
		m.WriteByte(byte(n - 5))
	default:
		var b []byte
		x := n
		for i := 0; i < 4; i++ {
			b = append(b, byte(x))
			if x >>= 8; x == 0 || x == -1 {
				break
			}
		}
		if n < 0 {
			m.WriteByte(byte(-len(b)))
		} else {
			m.WriteByte(byte(len(b)))
		}
		m.Write(b)
	}
}

func (m *marshaler) raw(s string) { m.long(len(s)); m.WriteString(s) }

func (m *marshaler) symbol(s string) {
	if i, ok := m.syms[s]; ok {
		m.WriteByte(';')
		m.long(i)
		return
	}
	m.syms[s] = len(m.syms)
	m.WriteByte(':')
	m.raw(s)
}

func (m *marshaler) value(v any) {
	switch x := v.(type) {
	case nil:
		m.WriteByte('0')
	case bool:
		if x {
			m.WriteByte('T')
		} else {
			m.WriteByte('F')
		}
	case int:
		m.WriteByte('i')
		m.long(x)
	case string:
		m.WriteString(`I"`)
		m.raw(x)
		m.long(1)
		m.symbol("E")
		m.WriteByte('T')
	case rbSymbol:
		m.symbol(string(x))
	case []any:
		m.WriteByte('[')
		m.long(len(x))
		for _, e := range x {
			m.value(e)
		}
	case []string:
		m.WriteByte('[')
		m.long(len(x))
		for _, e := range x {
			m.value(e)
		}
	case rbHash:
		m.WriteByte('{')
		m.long(len(x))
		for _, p := range x {
			m.value(p.k)
			m.value(p.v)
		}
	case rbUser:
		m.WriteByte('U')
		m.symbol(x.class)
		m.value(x.v)
	case rbDump:
		m.WriteByte('u')
		m.symbol(x.class)
		m.raw(string(x.b))
	case rbObject:
		m.WriteByte('o')
		m.symbol(x.class)
		m.long(len(x.vars) / 2)
		for i := 0; i < len(x.vars); i += 2 {
			m.symbol(x.vars[i].(string))
			m.value(x.vars[i+1])
		}
	}
}

func rbTime(t time.Time) any {
	t = t.UTC()
	p := uint32(1)<<31 | uint32(1)<<30 | uint32(t.Year()-1900)<<14 | uint32(t.Month()-1)<<10 | uint32(t.Day())<<5 | uint32(t.Hour())
	s := uint32(t.Minute())<<26 | uint32(t.Second())<<20
	b := binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(nil, p), s)
	return rbDump{"Time", b}
}
