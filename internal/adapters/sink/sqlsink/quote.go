package sqlsink

import "strings"

// quoter wraps column names in the identifier quote of a dialect, so reserved
// words like the duco "show" column work everywhere.
type quoter string

func (q quoter) ident(name string) string {
	return string(q) + name + string(q)
}

func (q quoter) list(names []string) string {
	return q.join(names, ", ", func(quoted string) string { return quoted })
}

// assignments sets each column to the value that valueOf returns for its
// quoted name.
func (q quoter) assignments(names []string, valueOf func(quoted string) string) string {
	return q.join(names, ", ", func(quoted string) string { return quoted + " = " + valueOf(quoted) })
}

// sameIn is the condition that two table aliases agree on each column.
func (q quoter) sameIn(names []string, left, right string) string {
	return q.join(names, " AND ", func(quoted string) string {
		return left + "." + quoted + " = " + right + "." + quoted
	})
}

func (q quoter) join(names []string, separator string, format func(quoted string) string) string {
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = format(q.ident(name))
	}
	return strings.Join(parts, separator)
}
