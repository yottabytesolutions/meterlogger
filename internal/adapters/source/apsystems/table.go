package apsystems

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// maxRowspan bounds the cells a corrupt page can expand to. Real spans cover the
// channels of one inverter.
const maxRowspan = 16

// pageTables returns the cell texts of every table on the page, row by row. A
// cell with a rowspan is repeated in each row it covers, so all rows of a table
// have the same columns. A nested table is a table of its own; its text is also
// part of the cell that holds it.
func pageTables(page []byte) ([][][]string, error) {
	doc, err := html.Parse(bytes.NewReader(page))
	if err != nil {
		return nil, fmt.Errorf("parse HTML: %w", err)
	}
	rows := make(map[*html.Node][][]string)
	spans := make(map[*html.Node]rowspans)
	var tables []*html.Node
	for node := range doc.Descendants() {
		if node.DataAtom == atom.Table {
			tables = append(tables, node)
			spans[node] = make(rowspans)
		}
		if node.DataAtom != atom.Tr {
			continue
		}
		if table := enclosingTable(node); table != nil {
			rows[table] = append(rows[table], rowCells(node, spans[table]))
		}
	}
	found := make([][][]string, 0, len(tables))
	for _, table := range tables {
		found = append(found, rows[table])
	}
	return found, nil
}

func enclosingTable(node *html.Node) *html.Node {
	for parent := node.Parent; parent != nil; parent = parent.Parent {
		if parent.DataAtom == atom.Table {
			return parent
		}
	}
	return nil
}

func rowCells(row *html.Node, spans rowspans) []string {
	cells := spans.fill(nil)
	for node := range row.ChildNodes() {
		if node.DataAtom != atom.Td && node.DataAtom != atom.Th {
			continue
		}
		text := nodeText(node)
		spans.add(len(cells), text, rowspan(node))
		cells = spans.fill(append(cells, text))
	}
	return cells
}

type spannedCell struct {
	text     string
	rowsLeft int
}

// rowspans holds, per column, the cell that still covers the rows below it.
type rowspans map[int]spannedCell

func (s rowspans) add(column int, text string, rows int) {
	if rows > 1 {
		s[column] = spannedCell{text: text, rowsLeft: rows - 1}
	}
}

func (s rowspans) fill(cells []string) []string {
	for {
		column := len(cells)
		cell, ok := s[column]
		if !ok {
			return cells
		}
		cells = append(cells, cell.text)
		cell.rowsLeft--
		s[column] = cell
		if cell.rowsLeft == 0 {
			delete(s, column)
		}
	}
}

func rowspan(cell *html.Node) int {
	for _, attr := range cell.Attr {
		if attr.Key != "rowspan" {
			continue
		}
		if rows, err := strconv.Atoi(attr.Val); err == nil {
			return min(rows, maxRowspan)
		}
	}
	return 1
}

func nodeText(node *html.Node) string {
	var text strings.Builder
	for child := range node.Descendants() {
		if child.Type == html.TextNode {
			text.WriteString(child.Data)
		}
	}
	return strings.Join(strings.Fields(text.String()), " ")
}
