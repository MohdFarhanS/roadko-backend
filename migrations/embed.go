package migrations

import "embed"

// Files embeds all SQL migration files so binaries and tests never depend on working directory paths.
//
//go:embed *.sql
var Files embed.FS
