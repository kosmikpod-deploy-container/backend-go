package migrations

import "embed"

// FS embeds SQL migration files for automatic startup schema setup.
//
//go:embed *.sql
var FS embed.FS
