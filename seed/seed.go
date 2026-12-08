// Package seed embeds the dev seed SQL.
package seed

import _ "embed"

//go:embed seed.sql
var SQL string
