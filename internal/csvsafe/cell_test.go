package csvsafe

import "testing"

func TestCellEscapesSpreadsheetFormulas(t *testing.T) {
	tests := []struct {
		value string
		want  string
	}{
		{"=1+1", "'=1+1"},
		{"+SUM(A1:A2)", "'+SUM(A1:A2)"},
		{"-1+CMD()", "'-1+CMD()"},
		{"@SUM(A1)", "'@SUM(A1)"},
		{" \t=1+1", "' \t=1+1"},
		{"ordinary text", "ordinary text"},
		{"", ""},
	}
	for _, tc := range tests {
		if got := Cell(tc.value); got != tc.want {
			t.Errorf("Cell(%q) = %q, want %q", tc.value, got, tc.want)
		}
	}
}
