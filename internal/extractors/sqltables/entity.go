package sqltables

import (
	"regexp"
	"strings"
)

// An object mapper's query language reads like SQL and names classes: `SELECT s FROM
// Shipment s` is JPQL or DQL, and there is no table Shipment.

// entityQuery matches a query that selects its FROM clause's alias, or builds an object,
// which SQL has no word for.
var entityQuery = regexp.MustCompile(`(?i)^\s*SELECT\s+(?:DISTINCT\s+)?(?:(NEW\s+[\w.]+\s*\()|(\w+)\s+FROM\s+[\w.\\{}]+\s+(?:AS\s+)?(\w+))`)

// NamesEntities reports that a query is an object mapper's by its own shape.
func NamesEntities(text string) bool {
	m := entityQuery.FindStringSubmatch(text)
	return m != nil && (m[1] != "" || m[2] == m[3])
}

// EntityNamed reports that a table is written as a class is: Shipment, OrderItem.
func EntityNamed(table string) bool {
	return table[0] >= 'A' && table[0] <= 'Z' && strings.ToUpper(table) != table
}
