package chat

import "strings"

const gutter = 2

// hang indents a code block so it sits inside the margin.
func hang(rows []string) []string {
	out := make([]string, len(rows))
	for i, row := range rows {
		if row != "" {
			row = strings.Repeat(" ", gutter) + row
		}
		out[i] = row
	}
	return out
}
