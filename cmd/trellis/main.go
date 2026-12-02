// Command trellis: WordPress servers and deploys from one trellis.yml.
package main

import (
	"os"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/cli"
)

// version is set at build time (-ldflags "-X main.version=…").
var version = "dev"

func main() {
	os.Exit(cli.Execute(app.New(version), os.Args[1:]))
}
