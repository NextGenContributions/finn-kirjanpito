// Package csvsafe provides spreadsheet-safe CSV cell values.
package csvsafe

import "strings"

// Cell prefixes formula-like text so spreadsheet applications treat it as data.
func Cell(value string) string {
	trimmed := strings.TrimLeft(value, " \t\r\n")
	if value == "" {
		return value
	}
	if strings.ContainsRune("=+-@\t\r\n", rune(value[0])) ||
		(len(trimmed) > 0 && strings.ContainsRune("=+-@", rune(trimmed[0]))) {
		return "'" + value
	}
	return value
}
