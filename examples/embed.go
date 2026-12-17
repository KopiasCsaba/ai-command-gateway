// Package examples holds the starter configuration written by "ai-command-gateway
// init" and on first run. The files are real files so they can be read,
// copied and tested as they are.
package examples

import "embed"

// Files is the starter set: config.yml, apps.d/, profiles.d/ and the JSON
// Schemas of the YAML files in schemas/.
// Files ending in .disabled are shipped but inactive.
//
//go:embed config.yml apps.d profiles.d schemas
var Files embed.FS
