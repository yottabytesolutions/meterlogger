package apsystems

import (
	"slices"
	"strings"
	"testing"
)

func TestTableRows(t *testing.T) {
	tests := []struct {
		name, page string
		want       [][]string
	}{
		{"no table", "<p>offline</p>", nil},
		{
			"whitespace is normalised", "<table><tr><th> A\n b </th><td>1&#176;C</td></tr></table>",
			[][]string{{"A b", "1°C"}},
		},
		{
			"spans in the middle and at the end",
			"<table><tr><td>a<td rowspan=3>x<td>b<td rowspan=2>y</tr><tr><td>c<td>d</tr><tr><td>e<td>f</tr></table>",
			[][]string{{"a", "x", "b", "y"}, {"c", "x", "d", "y"}, {"e", "x", "f"}},
		},
		{
			"adjacent spans", "<table><tr><td rowspan=2>x<td rowspan=2>y<td>a</tr><tr><td>b</tr></table>",
			[][]string{{"x", "y", "a"}, {"x", "y", "b"}},
		},
		{
			"span ends with its table",
			"<table><tr><td rowspan=9>x</tr></table><table><tr><td>a</tr></table>",
			[][]string{{"x"}, {"a"}},
		},
		{
			"unusable rowspan", "<table><tr><td rowspan=two>x<td rowspan=-1>y</tr><tr><td>a</tr></table>",
			[][]string{{"x", "y"}, {"a"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tableRows([]byte(tt.page))
			if err != nil {
				t.Fatalf("tableRows: %v", err)
			}
			if !slices.EqualFunc(got, tt.want, slices.Equal) {
				t.Errorf("tableRows() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestTableRows_BoundsRowspan(t *testing.T) {
	rows, err := tableRows([]byte("<table><tr><td rowspan=999999999>x</tr>" + strings.Repeat("<tr></tr>", 100)))
	if err != nil {
		t.Fatalf("tableRows: %v", err)
	}
	covered := 0
	for _, cells := range rows {
		covered += len(cells)
	}
	if covered != maxRowspan {
		t.Errorf("span covers %d rows, want %d", covered, maxRowspan)
	}
}
