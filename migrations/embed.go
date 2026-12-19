// Package migrations embeds the versioned SQL schema so that every EventForge
// binary carries exactly the schema it was built against.
package migrations

import "embed"

// FS holds the goose migration files.
//
//go:embed *.sql
var FS embed.FS
