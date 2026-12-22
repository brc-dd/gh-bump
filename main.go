// Command gh-bump is a GitHub CLI extension for releasing packages.
package main

import (
	"os"

	"github.com/brc-dd/gh-bump/internal/cli"
)

func main() {
	os.Exit(cli.Main())
}
